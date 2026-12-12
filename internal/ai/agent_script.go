package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dop251/goja"
)

// scriptHostFunc is one canvas operation callable from scripts; args is the JSON of the JS argument ("null" when absent).
// The returned value must be JSON-serialisable; it is handed to the script as a plain JS object.
type scriptHostFunc func(ctx context.Context, args json.RawMessage) (any, error)

// scriptRunOptions bounds one script run.
type scriptRunOptions struct {
	Timeout   time.Duration // 0 -> 5s
	MaxCalls  int           // 0 -> 40 host calls
	MaxOutput int           // 0 -> 16 KiB of captured console output
}

// scriptRunResult is what a script run hands back to the model.
type scriptRunResult struct {
	Value any      `json:"value,omitempty"`
	Logs  []string `json:"logs,omitempty"`
	Calls int      `json:"calls"`
}

const (
	scriptFileName      = "script.js"
	scriptMaxCallStack  = 1024
	scriptTruncatedLine = "…(output truncated)"
)

// The user source starts on the second line of the wrapper; the return value is
// serialised inside the VM so getters/toJSON run under the same interrupt guard.
const (
	scriptWrapHead  = "JSON.stringify((function(){\n"
	scriptWrapTail  = "\n})())"
	scriptWrapLines = 1
)

// runAgentScript runs src in a fresh goja runtime.
func runAgentScript(ctx context.Context, src string, args json.RawMessage, host map[string]scriptHostFunc, opts scriptRunOptions) (res *scriptRunResult, err error) {
	if opts.Timeout <= 0 {
		opts.Timeout = 5 * time.Second
	}
	if opts.MaxCalls <= 0 {
		opts.MaxCalls = 40
	}
	if opts.MaxOutput <= 0 {
		opts.MaxOutput = 16 << 10
	}
	prg, err := goja.Compile(scriptFileName, scriptWrapHead+src+scriptWrapTail, false)
	if err != nil {
		return nil, scriptCompileError(err)
	}

	runCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	vm := goja.New()
	vm.SetMaxCallStackSize(scriptMaxCallStack)
	go func() {
		<-runCtx.Done()
		vm.Interrupt(runCtx.Err())
	}()
	defer func() {
		if r := recover(); r != nil {
			res, err = nil, fmt.Errorf("script panic: %v", r)
		}
	}()

	s := &scriptSession{vm: vm, ctx: runCtx, opts: opts, res: &scriptRunResult{}}
	s.jsonParse, _ = goja.AssertFunction(vm.Get("JSON").ToObject(vm).Get("parse"))
	s.jsonStringify, _ = goja.AssertFunction(vm.Get("JSON").ToObject(vm).Get("stringify"))
	if err := s.install(args, host); err != nil {
		return nil, err
	}

	out, err := vm.RunProgram(prg)
	if err != nil {
		var interrupted *goja.InterruptedError
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.As(err, &interrupted):
			return nil, fmt.Errorf("script timed out after %s", opts.Timeout)
		}
		return nil, scriptRuntimeError(err)
	}
	if !goja.IsUndefined(out) {
		if err := json.Unmarshal([]byte(out.String()), &s.res.Value); err != nil {
			return nil, fmt.Errorf("script result: %w", err)
		}
	}
	return s.res, nil
}

// scriptSession holds the per-run state shared by the installed globals.
type scriptSession struct {
	vm                       *goja.Runtime
	ctx                      context.Context
	opts                     scriptRunOptions
	res                      *scriptRunResult
	jsonParse, jsonStringify goja.Callable
	outBytes                 int
	truncated                bool
}

// install defines the `canvas`, `args` and `console` globals.
func (s *scriptSession) install(args json.RawMessage, host map[string]scriptHostFunc) error {
	argv := goja.Null()
	if raw := strings.TrimSpace(string(args)); raw != "" {
		v, err := s.jsonParse(goja.Undefined(), s.vm.ToValue(raw))
		if err != nil {
			return fmt.Errorf("script args: %w", err)
		}
		argv = v
	}
	canvas := s.vm.NewObject()
	for name, fn := range host {
		if err := canvas.Set(name, s.hostBridge(fn)); err != nil {
			return err
		}
	}
	console := s.vm.NewObject()
	for _, name := range []string{"log", "info", "warn", "error"} {
		if err := console.Set(name, s.consoleLog); err != nil {
			return err
		}
	}
	for name, v := range map[string]any{"canvas": canvas, "args": argv, "console": console} {
		if err := s.vm.Set(name, v); err != nil {
			return err
		}
	}
	return nil
}

// hostBridge adapts a host func to a JS function that exchanges plain JSON values.
func (s *scriptSession) hostBridge(fn scriptHostFunc) func(goja.FunctionCall) goja.Value {
	return func(call goja.FunctionCall) goja.Value {
		if s.res.Calls >= s.opts.MaxCalls {
			s.throw(fmt.Sprintf("canvas call limit (%d) reached", s.opts.MaxCalls))
		}
		s.res.Calls++
		in := json.RawMessage("null")
		if arg := call.Argument(0); !goja.IsUndefined(arg) && !goja.IsNull(arg) {
			b, err := json.Marshal(arg.Export())
			if err != nil {
				s.throw("invalid canvas argument: " + err.Error())
			}
			in = b
		}
		out, err := callScriptHost(s.ctx, fn, in)
		if err != nil {
			s.throw(err.Error())
		}
		v, err := s.jsonParse(goja.Undefined(), s.vm.ToValue(string(out)))
		if err != nil {
			s.throw(err.Error())
		}
		return v
	}
}

// callScriptHost runs fn and marshals its result, converting panics into errors.
func callScriptHost(ctx context.Context, fn scriptHostFunc, in json.RawMessage) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("canvas call panicked: %v", r)
		}
	}()
	v, err := fn(ctx, in)
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// consoleLog captures one console line until MaxOutput bytes have been written.
func (s *scriptSession) consoleLog(call goja.FunctionCall) goja.Value {
	if s.truncated {
		return goja.Undefined()
	}
	parts := make([]string, len(call.Arguments))
	for i, a := range call.Arguments {
		parts[i] = s.formatLogArg(a)
	}
	line := strings.Join(parts, " ")
	if s.outBytes+len(line) > s.opts.MaxOutput {
		s.truncated = true
		s.res.Logs = append(s.res.Logs, scriptTruncatedLine)
		return goja.Undefined()
	}
	s.outBytes += len(line)
	s.res.Logs = append(s.res.Logs, line)
	return goja.Undefined()
}

// formatLogArg renders plain objects and arrays as JSON and everything else as JS String() does.
func (s *scriptSession) formatLogArg(v goja.Value) string {
	if obj, ok := v.(*goja.Object); ok && obj.ClassName() != "Error" && obj.ClassName() != "Function" {
		if out, err := s.jsonStringify(goja.Undefined(), v); err == nil && !goja.IsUndefined(out) {
			return out.String()
		}
	}
	return v.String()
}

// throw raises a catchable JS Error carrying msg.
func (s *scriptSession) throw(msg string) {
	errObj, err := s.vm.New(s.vm.Get("Error"), s.vm.ToValue(msg))
	if err != nil {
		panic(s.vm.NewGoError(errors.New(msg)))
	}
	panic(errObj)
}

// scriptCompileError reports a compile error with the line relative to the user's source.
func scriptCompileError(err error) error {
	var ce *goja.CompilerError
	switch e := err.(type) {
	case *goja.CompilerSyntaxError:
		ce = &e.CompilerError
	case *goja.CompilerReferenceError:
		ce = &e.CompilerError
	}
	if ce == nil || ce.File == nil {
		return fmt.Errorf("script: %w", err)
	}
	kind := "SyntaxError"
	if _, ok := err.(*goja.CompilerReferenceError); ok {
		kind = "ReferenceError"
	}
	pos := ce.File.Position(ce.Offset)
	return fmt.Errorf("%s: %s (line %d)", kind, ce.Message, pos.Line-scriptWrapLines)
}

// scriptRuntimeError reports an uncaught JS exception with the line of the innermost script frame.
func scriptRuntimeError(err error) error {
	var (
		ex    *goja.Exception
		so    *goja.StackOverflowError
		msg   = "script error"
		stack []goja.StackFrame
	)
	switch {
	case errors.As(err, &so):
		msg, stack = "RangeError: Maximum call stack size exceeded", so.Stack()
	case errors.As(err, &ex):
		if v := ex.Value(); v != nil {
			msg = v.String()
		}
		stack = ex.Stack()
	default:
		return fmt.Errorf("script: %w", err)
	}
	for _, f := range stack {
		if p := f.Position(); p.Filename == scriptFileName && p.Line > scriptWrapLines {
			return fmt.Errorf("%s (line %d)", msg, p.Line-scriptWrapLines)
		}
	}
	return errors.New(msg)
}
