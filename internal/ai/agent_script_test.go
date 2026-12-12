package ai

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAgentScriptReturnsPlainValues(t *testing.T) {
	res, err := runAgentScript(context.Background(), `
const ids = [1, 2].map(n => "n" + n);
return {ids, nested: {ok: true, none: null}, count: ids.length};`, nil, nil, scriptRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"ids":    []any{"n1", "n2"},
		"nested": map[string]any{"ok": true, "none": nil},
		"count":  float64(2),
	}
	if !reflect.DeepEqual(res.Value, want) {
		t.Fatalf("value = %#v, want %#v", res.Value, want)
	}

	res, err = runAgentScript(context.Background(), `const x = 1;`, nil, nil, scriptRunOptions{})
	if err != nil || res.Value != nil {
		t.Fatalf("undefined return: value=%#v err=%v", res, err)
	}
}

func TestAgentScriptHostRoundTrip(t *testing.T) {
	var got json.RawMessage
	host := map[string]scriptHostFunc{
		"draw": func(_ context.Context, args json.RawMessage) (any, error) {
			got = args
			return map[string]any{"added": []string{"a", "b"}, "stats": map[string]int{"nodes": 2}}, nil
		},
		"read": func(_ context.Context, args json.RawMessage) (any, error) {
			if string(args) != "null" {
				t.Errorf("read args = %s, want null", args)
			}
			return nil, nil
		},
	}
	res, err := runAgentScript(context.Background(), `
const r = canvas.draw({nodes: [{id: "a", label: "A"}], edges: []});
const empty = canvas.read();
return {first: r.added[0], isArray: Array.isArray(r.added), nodes: r.stats.nodes, keys: Object.keys(r).length, empty};`,
		nil, host, scriptRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var gotArgs map[string]any
	if err := json.Unmarshal(got, &gotArgs); err != nil {
		t.Fatalf("host args %s: %v", got, err)
	}
	if want := map[string]any{"nodes": []any{map[string]any{"id": "a", "label": "A"}}, "edges": []any{}}; !reflect.DeepEqual(gotArgs, want) {
		t.Fatalf("host args = %#v", gotArgs)
	}
	want := map[string]any{"first": "a", "isArray": true, "nodes": float64(2), "keys": float64(2), "empty": nil}
	if !reflect.DeepEqual(res.Value, want) {
		t.Fatalf("value = %#v, want %#v", res.Value, want)
	}
	if res.Calls != 2 {
		t.Fatalf("calls = %d, want 2", res.Calls)
	}
}

func TestAgentScriptHostErrors(t *testing.T) {
	host := map[string]scriptHostFunc{
		"remove": func(context.Context, json.RawMessage) (any, error) { return nil, errors.New("unknown id x") },
		"boom":   func(context.Context, json.RawMessage) (any, error) { panic("kaboom") },
	}
	res, err := runAgentScript(context.Background(), `
try { canvas.remove({ids: ["x"]}); } catch (e) { return {caught: e.message, isError: e instanceof Error}; }`,
		nil, host, scriptRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"caught": "unknown id x", "isError": true}; !reflect.DeepEqual(res.Value, want) {
		t.Fatalf("value = %#v", res.Value)
	}

	_, err = runAgentScript(context.Background(), "const a = 1;\ncanvas.remove({ids: []});", nil, host, scriptRunOptions{})
	if err == nil || !strings.Contains(err.Error(), "unknown id x") || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("uncaught host error = %v", err)
	}

	_, err = runAgentScript(context.Background(), `canvas.boom();`, nil, host, scriptRunOptions{})
	if err == nil || !strings.Contains(err.Error(), "kaboom") {
		t.Fatalf("host panic = %v", err)
	}
}

func TestAgentScriptCallLimit(t *testing.T) {
	host := map[string]scriptHostFunc{"read": func(context.Context, json.RawMessage) (any, error) { return 1, nil }}
	_, err := runAgentScript(context.Background(), `for (;;) canvas.read();`, nil, host, scriptRunOptions{MaxCalls: 3})
	if err == nil || !strings.Contains(err.Error(), "canvas call limit (3) reached") {
		t.Fatalf("err = %v", err)
	}
}

func TestAgentScriptConsoleCapture(t *testing.T) {
	res, err := runAgentScript(context.Background(), `
console.log("a", 1, {b: [2]}, null);
console.warn(new Error("bad"));
for (let i = 0; i < 10; i++) console.info("0123456789");`, nil, nil, scriptRunOptions{MaxOutput: 60})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`a 1 {"b":[2]} null`, "Error: bad", "0123456789", "0123456789", "0123456789", scriptTruncatedLine}
	if !reflect.DeepEqual(res.Logs, want) {
		t.Fatalf("logs = %q, want %q", res.Logs, want)
	}
}

func TestAgentScriptArgsGlobal(t *testing.T) {
	res, err := runAgentScript(context.Background(), `return args.ids.length + ":" + args.mode;`,
		json.RawMessage(`{"ids":["a","b"],"mode":"tight"}`), nil, scriptRunOptions{})
	if err != nil || res.Value != "2:tight" {
		t.Fatalf("value = %#v err = %v", res, err)
	}
	res, err = runAgentScript(context.Background(), `return args === null;`, nil, nil, scriptRunOptions{})
	if err != nil || res.Value != true {
		t.Fatalf("empty args: value = %#v err = %v", res, err)
	}
}

func TestAgentScriptErrorLines(t *testing.T) {
	_, err := runAgentScript(context.Background(), "const a = 1;\nconst b = ;\n", nil, nil, scriptRunOptions{})
	if err == nil || !strings.HasPrefix(err.Error(), "SyntaxError") || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("syntax err = %v", err)
	}
	_, err = runAgentScript(context.Background(), "const a = 1;\n\nthrow new TypeError('nope');", nil, nil, scriptRunOptions{})
	if err == nil || err.Error() != "TypeError: nope (line 3)" {
		t.Fatalf("runtime err = %v", err)
	}
}

func TestAgentScriptTimeout(t *testing.T) {
	start := time.Now()
	_, err := runAgentScript(context.Background(), `while (true) {}`, nil, nil, scriptRunOptions{Timeout: 100 * time.Millisecond})
	if err == nil || err.Error() != "script timed out after 100ms" {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("timeout took %s", time.Since(start))
	}
}

func TestAgentScriptContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	host := map[string]scriptHostFunc{"read": func(context.Context, json.RawMessage) (any, error) {
		cancel()
		return nil, nil
	}}
	_, err := runAgentScript(ctx, `canvas.read(); while (true) {}`, nil, host, scriptRunOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
