package reactagent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultMaxTurns bounds the ReAct loop when Config.MaxTurns <= 0.
const DefaultMaxTurns = 8

// TransformContextFunc mirrors pi-agent-core's transformContext hook:
// runs right before each LLM call to prune history or inject fresh environment context.
type TransformContextFunc func(ctx context.Context, turn int, messages []Message) ([]Message, error)

// BeforeToolCallFunc runs before executing a tool call. If it returns a non-nil *ToolResult,
// tool execution is skipped and that result (including IsError / Terminate) is used directly.
type BeforeToolCallFunc func(ctx context.Context, turn int, call ToolCall) (*ToolResult, error)

// AfterToolCallFunc runs after a tool finishes, allowing result post-processing or early termination hints.
type AfterToolCallFunc func(ctx context.Context, turn int, call ToolCall, result ToolResult) ToolResult

// NoToolCallRecoveryFunc is an optional hook invoked when the model finishes a turn without calling
// any tool (e.g., if a domain requires at least one tool commit or wants to rescue raw JSON output).
// Returning a non-empty followUpUserPrompt appends a user message and continues to the next turn.
type NoToolCallRecoveryFunc func(ctx context.Context, turn int, assistant Message) (followUpUserPrompt string, terminate bool, err error)

// Config configures a ReAct Agent instance.
type Config struct {
	Model              string
	SystemPrompt       string
	Streamer           ModelStreamer
	Tools              []ToolSpec
	MaxTurns           int
	MaxTokens          int
	Temperature        float64
	Reasoning          string // thinking level forwarded as StreamRequest.Reasoning
	FirstTurnToolForce bool   // If true, sets ToolChoice="required" on Turn 1 when Tools exist
	ToolExecution      ExecutionMode
	TransformContext   TransformContextFunc
	BeforeToolCall     BeforeToolCallFunc
	AfterToolCall      AfterToolCallFunc
	OnNoToolCall       NoToolCallRecoveryFunc
	// WrapUpPrompt, when set, keeps a run that exhausts MaxTurns right after a tool batch from
	// stopping silently: the agent appends it as a user message and runs one extra turn with
	// tool calling disabled, so the model reports what it finished and what is left.
	WrapUpPrompt string
	// Compaction keeps long runs inside the model's context window (see CompactionConfig).
	Compaction CompactionConfig
	// MaxStreamRetries repeats a model call that broke off after it started streaming, when
	// IsRetryable says the error is transient (EventAssistantRetry tells listeners to drop the
	// partial output). Failures before the first byte are the streamer's to retry.
	MaxStreamRetries int
	IsRetryable      func(error) bool
}

// RunResult holds the final conversation transcript, aggregated usage, and stop metadata.
type RunResult struct {
	FinalText  string       `json:"finalText"`
	Messages   []Message    `json:"messages"`
	ToolLog    []ToolResult `json:"toolLog,omitempty"`
	Turns      int          `json:"turns"`
	TotalUsage Usage        `json:"totalUsage"`
	ElapsedMs  int64        `json:"elapsedMs"`
	StopReason StopReason   `json:"stopReason"`
}

// Agent executes a pi-agent-core-style stateful ReAct loop (Think -> Tool Calls -> Observe -> Repeat).
type Agent struct {
	cfg      Config
	toolMap  map[string]ToolSpec
	toolDefs []ToolDefinition
}

// New constructs a ReAct Agent from Config.
func New(cfg Config) (*Agent, error) {
	if cfg.Streamer == nil {
		return nil, errors.New("reactagent: Config.Streamer is required")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, errors.New("reactagent: Config.Model is required")
	}
	if cfg.MaxTurns <= 0 {
		cfg.MaxTurns = DefaultMaxTurns
	}
	if cfg.ToolExecution == "" {
		cfg.ToolExecution = ModeParallel
	}

	tmap := make(map[string]ToolSpec, len(cfg.Tools))
	tdefs := make([]ToolDefinition, 0, len(cfg.Tools))
	for _, t := range cfg.Tools {
		name := strings.TrimSpace(t.Name)
		if name == "" || t.Execute == nil {
			return nil, fmt.Errorf("reactagent: invalid ToolSpec %q (missing name or Execute)", t.Name)
		}
		if _, dup := tmap[name]; dup {
			return nil, fmt.Errorf("reactagent: duplicate ToolSpec %q", name)
		}
		t.Name = name
		tmap[name] = t
		tdefs = append(tdefs, t.Definition())
	}

	return &Agent{
		cfg:      cfg,
		toolMap:  tmap,
		toolDefs: tdefs,
	}, nil
}

// RunPrompt is a convenience wrapper around Run for a single user prompt plus optional prior history.
func (a *Agent) RunPrompt(ctx context.Context, history []Message, userPrompt string, onEvent EventListener) (*RunResult, error) {
	msgs := make([]Message, 0, len(history)+1)
	msgs = append(msgs, history...)
	msgs = append(msgs, Message{Role: RoleUser, Content: userPrompt})
	return a.Run(ctx, msgs, onEvent)
}

// Run executes the multi-turn ReAct loop on initialMessages until the model concludes,
// a tool batch requests Terminate=true, MaxTurns is reached, or ctx is canceled.
//
// Like pi-agent-core, a failed or aborted run still reports what happened: on error the returned
// *RunResult is non-nil (StopError / StopAborted) and carries the partial transcript and the usage
// consumed before the failure, so hosts can bill accurately and salvage drafts.
func (a *Agent) Run(ctx context.Context, initialMessages []Message, onEvent EventListener) (*RunResult, error) {
	startTime := time.Now()
	var emitMu sync.Mutex
	emit := func(ev Event) {
		if onEvent == nil {
			return
		}
		ev.Timestamp = time.Now()
		emitMu.Lock()
		defer emitMu.Unlock()
		onEvent(ev)
	}

	messages := make([]Message, len(initialMessages))
	copy(messages, initialMessages)

	var (
		totalUsage Usage
		allTools   []ToolResult
		finalText  string
		stopReason = StopMaxTurns
		turnsRun   int
	)

	finish := func(reason StopReason) *RunResult {
		elapsed := time.Since(startTime).Milliseconds()
		totCopy := totalUsage
		emit(Event{
			Type:       EventAgentEnd,
			Turn:       turnsRun,
			Usage:      &totCopy,
			DurationMs: elapsed,
			StopReason: reason,
		})
		return &RunResult{
			FinalText:  finalText,
			Messages:   messages,
			ToolLog:    allTools,
			Turns:      turnsRun,
			TotalUsage: totalUsage,
			ElapsedMs:  elapsed,
			StopReason: reason,
		}
	}
	fail := func(err error) (*RunResult, error) {
		emit(Event{Type: EventAgentError, Turn: turnsRun, Err: err, ErrorText: err.Error()})
		reason := StopError
		if ctx.Err() != nil {
			reason = StopAborted
		}
		return finish(reason), err
	}

	emit(Event{Type: EventAgentStart})

	// usedTokens is the provider-reported size of the context up to messages[:usedAt]; newer
	// messages are estimated. It drives threshold compaction.
	usedTokens, usedAt := 0, 0
	lastTurnRanTools := false
	unfinishedTurns := 0 // consecutive turns that ended with neither a tool call nor an answer
	for turn := 1; turn <= a.cfg.MaxTurns; turn++ {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		turnsRun = turn
		emit(Event{Type: EventTurnStart, Turn: turn})

		toolChoice := "auto"
		if turn == 1 && a.cfg.FirstTurnToolForce && len(a.toolDefs) > 0 {
			toolChoice = "required"
		}
		pruneOldImages(messages, a.cfg.Compaction.KeepRecentImages)
		if win := a.cfg.Compaction.ContextWindow; win > 0 {
			tokens := a.contextTokens(messages, usedTokens, usedAt)
			if tokens > win-a.cfg.Compaction.reserve(a.cfg.MaxTokens) {
				compacted, usage, changed, err := a.compact(ctx, turn, messages, "threshold", tokens, a.cfg.Compaction.keepRecent(), emit)
				totalUsage.Add(usage)
				if err != nil {
					return fail(err)
				}
				if changed {
					messages, usedTokens, usedAt = compacted, 0, 0
				}
			}
		}
		resp, compacted, usage, err := a.callModel(ctx, turn, messages, toolChoice, emit)
		messages = compacted
		totalUsage.Add(usage)
		if err != nil {
			return fail(err)
		}

		assistantMsg := resp.Message
		assistantMsg.Role = RoleAssistant
		turnUsage := resp.Usage
		totalUsage.Add(turnUsage)
		messages = append(messages, assistantMsg)
		usedTokens = int(turnUsage.PromptTokens + turnUsage.CompletionTokens)
		usedAt = len(messages)
		if strings.TrimSpace(assistantMsg.Content) != "" {
			finalText = strings.TrimSpace(assistantMsg.Content)
		}

		msgCopy := assistantMsg
		usageCopy := turnUsage
		emit(Event{
			Type:    EventAssistantEnd,
			Turn:    turn,
			Message: &msgCopy,
			Usage:   &usageCopy,
		})

		// Case 1: Model emitted no tool calls
		if len(assistantMsg.ToolCalls) == 0 {
			lastTurnRanTools = false
			stopReason = StopCompleted
			// A turn that ends without a tool call and without an answer is not a finished run: the
			// output limit cut it off (typically while reasoning) or the model returned nothing. Ask
			// it to continue instead of ending silently, a bounded number of times in a row.
			if nudge := unfinishedTurnPrompt(resp.FinishReason, assistantMsg.Content); nudge != "" &&
				unfinishedTurns < maxUnfinishedTurns && turn < a.cfg.MaxTurns {
				unfinishedTurns++
				emit(Event{Type: EventTurnEnd, Turn: turn, Message: &msgCopy, Usage: &usageCopy})
				if strings.TrimSpace(assistantMsg.Content) == "" {
					// Providers reject empty assistant messages; the nudge alone carries the context.
					messages = messages[:len(messages)-1]
				}
				messages = append(messages, Message{Role: RoleUser, Content: nudge})
				continue
			}
			if a.cfg.OnNoToolCall != nil {
				followUp, term, recErr := a.cfg.OnNoToolCall(ctx, turn, assistantMsg)
				if recErr != nil {
					return fail(recErr)
				}
				if !term && strings.TrimSpace(followUp) != "" {
					emit(Event{Type: EventTurnEnd, Turn: turn, Message: &msgCopy, Usage: &usageCopy})
					messages = append(messages, Message{Role: RoleUser, Content: followUp})
					if turn < a.cfg.MaxTurns {
						continue
					}
					// The host still wanted another turn but the budget is exhausted.
					stopReason = StopMaxTurns
					break
				}
			}
			emit(Event{Type: EventTurnEnd, Turn: turn, Message: &msgCopy, Usage: &usageCopy})
			break
		}

		// Case 2: Execute tool batch (sequential or parallel, preserving assistant source order).
		lastTurnRanTools = true
		unfinishedTurns = 0
		// A response cut off by the output token limit may carry truncated arguments that still
		// parse; mirror pi-agent-core and fail every call instead of executing them.
		var (
			batchResults []ToolResult
			allTerminate bool
			blocked      bool
		)
		if resp.FinishReason == FinishReasonLength {
			batchResults = a.failTruncatedToolCalls(turn, assistantMsg.ToolCalls, emit)
		} else {
			var execErr error
			batchResults, allTerminate, blocked, execErr = a.executeToolBatch(ctx, turn, assistantMsg.ToolCalls, emit)
			if execErr != nil {
				return fail(execErr)
			}
		}

		for _, tr := range batchResults {
			allTools = append(allTools, tr)
			messages = append(messages, Message{
				Role:       RoleTool,
				ToolCallID: tr.ToolCallID,
				ToolName:   tr.ToolName,
				Content:    tr.Content,
				IsError:    tr.IsError,
				ImageURLs:  tr.ImageURLs,
			})
		}

		emit(Event{
			Type:        EventTurnEnd,
			Turn:        turn,
			Message:     &msgCopy,
			ToolResults: batchResults,
			Usage:       &usageCopy,
		})

		if allTerminate {
			if blocked {
				stopReason = StopBlocked
			} else {
				stopReason = StopToolTerminated
			}
			break
		}
	}

	if stopReason == StopMaxTurns && lastTurnRanTools && strings.TrimSpace(a.cfg.WrapUpPrompt) != "" {
		turn := a.cfg.MaxTurns + 1
		turnsRun = turn
		emit(Event{Type: EventTurnStart, Turn: turn})
		messages = append(messages, Message{Role: RoleUser, Content: a.cfg.WrapUpPrompt})
		resp, compacted, usage, err := a.callModel(ctx, turn, messages, "none", emit)
		messages = compacted
		totalUsage.Add(usage)
		if err != nil {
			// The work itself is done; only its closing summary is missing. A canceled run still
			// reports as aborted, any other failure keeps the max-turns result.
			if ctx.Err() != nil {
				return fail(err)
			}
			return finish(stopReason), nil
		}
		assistantMsg := resp.Message
		assistantMsg.Role = RoleAssistant
		// Tool calls cannot run past the budget; an unanswered tool call would also break the
		// transcript for providers that require a result for every call.
		assistantMsg.ToolCalls = nil
		totalUsage.Add(resp.Usage)
		messages = append(messages, assistantMsg)
		if txt := strings.TrimSpace(assistantMsg.Content); txt != "" {
			finalText = txt
		}
		msgCopy := assistantMsg
		usageCopy := resp.Usage
		emit(Event{Type: EventAssistantEnd, Turn: turn, Message: &msgCopy, Usage: &usageCopy})
		emit(Event{Type: EventTurnEnd, Turn: turn, Message: &msgCopy, Usage: &usageCopy})
	}

	return finish(stopReason), nil
}

// contextTokens estimates the request size: the provider-reported size of messages[:usedAt]
// plus estimates for everything after it (system prompt and tools included when estimating).
func (a *Agent) contextTokens(messages []Message, usedTokens, usedAt int) int {
	if usedAt > 0 && usedAt <= len(messages) {
		return usedTokens + estimateMessagesTokens(messages[usedAt:])
	}
	tools := 0
	for _, d := range a.toolDefs {
		tools += len(d.Name) + len(d.Description) + 200
	}
	return estimateMessagesTokens(messages) + (len(a.cfg.SystemPrompt)+tools)/3
}

// callModel runs one model call, recovering from a context-length rejection by compacting once
// and from a stream that broke off midway by repeating the call. It returns the (possibly
// compacted) transcript and the usage of extra calls (summaries); the call's own usage is in resp.
func (a *Agent) callModel(ctx context.Context, turn int, messages []Message, toolChoice string, emit EventListener) (*StreamResponse, []Message, Usage, error) {
	var extra Usage
	overflowHandled := false
	for attempt := 0; ; attempt++ {
		streamed := false
		var partialCalls []string
		resp, err := a.streamAssistant(ctx, turn, messages, toolChoice, func(ev Event) {
			switch ev.Type {
			case EventTextDelta, EventReasoningDelta:
				streamed = true
			case EventToolCallDelta:
				streamed = true
				if ev.ToolCallID != "" && !slices.Contains(partialCalls, ev.ToolCallID) {
					partialCalls = append(partialCalls, ev.ToolCallID)
				}
			}
			emit(ev)
		})
		if err == nil {
			return resp, messages, extra, nil
		}
		if ctx.Err() != nil {
			return nil, messages, extra, err
		}
		retryEvent := Event{Type: EventAssistantRetry, Turn: turn, ToolCallIDs: partialCalls, Err: err, ErrorText: err.Error()}
		if errors.Is(err, ErrContextOverflow) && !overflowHandled {
			overflowHandled = true
			// The window was smaller than assumed: keep at most a third of what was sent verbatim.
			tokens := a.contextTokens(messages, 0, 0)
			keep := min(a.cfg.Compaction.keepRecent()/2, estimateMessagesTokens(messages)/3)
			compacted, usage, changed, cerr := a.compact(ctx, turn, messages, "overflow", tokens, keep, emit)
			extra.Add(usage)
			if cerr != nil {
				return nil, messages, extra, cerr
			}
			if !changed && !truncateToolResults(compacted) {
				return nil, messages, extra, err // nothing left to shrink
			}
			messages = compacted
			if streamed {
				emit(retryEvent)
			}
			continue
		}
		if streamed && attempt < a.cfg.MaxStreamRetries && a.cfg.IsRetryable != nil && a.cfg.IsRetryable(err) {
			emit(retryEvent)
			timer := time.NewTimer(time.Duration(500<<attempt) * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, messages, extra, ctx.Err()
			case <-timer.C:
			}
			continue
		}
		return nil, messages, extra, err
	}
}

// streamAssistant runs one model call on messages (after TransformContext) and forwards its
// reasoning, text and tool-call deltas as events.
func (a *Agent) streamAssistant(ctx context.Context, turn int, messages []Message, toolChoice string, emit EventListener) (*StreamResponse, error) {
	llmMessages := messages
	if a.cfg.TransformContext != nil {
		transformed, err := a.cfg.TransformContext(ctx, turn, messages)
		if err != nil {
			return nil, err
		}
		llmMessages = transformed
	}
	emit(Event{Type: EventAssistantStart, Turn: turn})
	return a.cfg.Streamer.StreamTurn(ctx, StreamRequest{
		Model:        a.cfg.Model,
		SystemPrompt: a.cfg.SystemPrompt,
		Messages:     llmMessages,
		Tools:        a.toolDefs,
		ToolChoice:   toolChoice,
		MaxTokens:    a.cfg.MaxTokens,
		Temperature:  a.cfg.Temperature,
		Reasoning:    a.cfg.Reasoning,
	}, func(ch StreamChunk) {
		switch ch.Type {
		case ChunkReasoningDelta:
			emit(Event{Type: EventReasoningDelta, Turn: turn, Delta: ch.Text})
		case ChunkTextDelta:
			emit(Event{Type: EventTextDelta, Turn: turn, Delta: ch.Text})
		case ChunkToolCallDelta:
			emit(Event{
				Type:       EventToolCallDelta,
				Turn:       turn,
				ToolCallID: ch.ToolCallID,
				ToolName:   ch.ToolName,
				Delta:      ch.ArgsDelta,
			})
		}
	})
}

// preparedToolCall is a tool call whose start event was emitted and whose BeforeToolCall hook ran.
// immediate is set when the outcome is known without executing the tool (unknown tool, blocked call).
type preparedToolCall struct {
	call      ToolCall
	spec      ToolSpec
	start     time.Time
	immediate *ToolResult
	blocked   bool
}

func (a *Agent) emitToolStart(turn int, call ToolCall, emit EventListener) time.Time {
	callCopy := call
	emit(Event{
		Type:       EventToolExecutionStart,
		Turn:       turn,
		ToolCallID: call.ID,
		ToolName:   call.Name,
		ToolCall:   &callCopy,
	})
	return time.Now()
}

func (a *Agent) prepareToolCall(ctx context.Context, turn int, call ToolCall, emit EventListener) (preparedToolCall, error) {
	p := preparedToolCall{call: call, start: a.emitToolStart(turn, call, emit)}
	spec, exists := a.toolMap[call.Name]
	if !exists {
		p.immediate = &ToolResult{
			Content: fmt.Sprintf("Unknown tool %q. Available tools: %s", call.Name, a.availableToolNames()),
			IsError: true,
		}
		return p, nil
	}
	p.spec = spec
	if a.cfg.BeforeToolCall != nil {
		blockedRes, err := a.cfg.BeforeToolCall(ctx, turn, call)
		if err != nil {
			return p, err
		}
		if blockedRes != nil {
			res := *blockedRes
			p.immediate = &res
			p.blocked = true
		}
	}
	return p, nil
}

// finishToolCall executes a prepared call (unless its outcome is immediate), applies AfterToolCall,
// and emits tool_execution_end. It only returns an error when ctx was canceled mid-execution.
func (a *Agent) finishToolCall(ctx context.Context, turn int, p preparedToolCall, emit EventListener) (ToolResult, error) {
	var res ToolResult
	if p.immediate != nil {
		res = *p.immediate
	} else {
		var err error
		res, err = a.invokeTool(ctx, turn, p, emit)
		if err != nil {
			return ToolResult{}, err
		}
		if a.cfg.AfterToolCall != nil {
			res = a.cfg.AfterToolCall(ctx, turn, p.call, res)
		}
	}
	res.ToolCallID = p.call.ID
	res.ToolName = p.call.Name

	callCopy := p.call
	resCopy := res
	emit(Event{
		Type:       EventToolExecutionEnd,
		Turn:       turn,
		ToolCallID: p.call.ID,
		ToolName:   p.call.Name,
		ToolCall:   &callCopy,
		ToolResult: &resCopy,
		DurationMs: time.Since(p.start).Milliseconds(),
	})
	return res, nil
}

// invokeTool runs the tool body. Tool failures (returned errors and panics) become IsError
// observations fed back to the model; a panicking tool must never take down the host process.
func (a *Agent) invokeTool(ctx context.Context, turn int, p preparedToolCall, emit EventListener) (res ToolResult, err error) {
	var updatesOpen atomic.Bool
	updatesOpen.Store(true)
	defer updatesOpen.Store(false)
	defer func() {
		if r := recover(); r != nil {
			res = ToolResult{Content: fmt.Sprintf("Tool %q failed with an internal error: %v", p.call.Name, r), IsError: true}
			err = nil
		}
	}()

	res, execErr := p.spec.Execute(ctx, p.call, func(updateData any) {
		// Updates pushed after the tool returned (e.g. from a leaked goroutine) would arrive
		// after tool_execution_end; drop them like pi-agent-core does.
		if !updatesOpen.Load() {
			return
		}
		emit(Event{
			Type:       EventToolExecutionUpdate,
			Turn:       turn,
			ToolCallID: p.call.ID,
			ToolName:   p.call.Name,
			UpdateData: updateData,
		})
	})
	if execErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ToolResult{}, ctxErr
		}
		res = ToolResult{
			Content: fmt.Sprintf("Tool %q error: %v", p.call.Name, execErr),
			IsError: true,
		}
	}
	return res, nil
}

func (a *Agent) failTruncatedToolCalls(turn int, calls []ToolCall, emit EventListener) []ToolResult {
	results := make([]ToolResult, len(calls))
	for i, call := range calls {
		p := preparedToolCall{
			call:  call,
			start: a.emitToolStart(turn, call, emit),
			immediate: &ToolResult{
				Content: fmt.Sprintf("Tool call %q was not executed: the response hit the output token limit, so its arguments may be truncated. Re-issue the tool call with complete arguments, splitting large payloads across several smaller calls.", call.Name),
				IsError: true,
			},
		}
		// Immediate outcomes never execute, so finishToolCall cannot fail here.
		results[i], _ = a.finishToolCall(context.Background(), turn, p, emit)
	}
	return results
}

func (a *Agent) executeToolBatch(
	ctx context.Context,
	turn int,
	calls []ToolCall,
	emit EventListener,
) (results []ToolResult, allTerminate bool, anyBlocked bool, err error) {
	n := len(calls)
	results = make([]ToolResult, n)

	// Mirrors pi-agent-core: if global mode is sequential OR any tool in batch specifies ModeSequential,
	// run the entire batch sequentially.
	runSequential := a.cfg.ToolExecution == ModeSequential || n == 1
	if !runSequential {
		for _, c := range calls {
			if spec, ok := a.toolMap[c.Name]; ok && spec.ExecutionMode == ModeSequential {
				runSequential = true
				break
			}
		}
	}

	if runSequential {
		for i, c := range calls {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, false, false, ctxErr
			}
			p, perr := a.prepareToolCall(ctx, turn, c, emit)
			if perr != nil {
				return nil, false, false, perr
			}
			res, ferr := a.finishToolCall(ctx, turn, p, emit)
			if ferr != nil {
				return nil, false, false, ferr
			}
			results[i] = res
			anyBlocked = anyBlocked || p.blocked
		}
	} else {
		// Preparation (start events + BeforeToolCall) runs in assistant source order so listeners
		// observe a deterministic lifecycle; only the tool bodies execute concurrently.
		prepared := make([]preparedToolCall, n)
		for i, c := range calls {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, false, false, ctxErr
			}
			p, perr := a.prepareToolCall(ctx, turn, c, emit)
			if perr != nil {
				return nil, false, false, perr
			}
			prepared[i] = p
			anyBlocked = anyBlocked || p.blocked
		}
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range prepared {
			if prepared[i].immediate != nil {
				results[i], errs[i] = a.finishToolCall(ctx, turn, prepared[i], emit)
				continue
			}
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx], errs[idx] = a.finishToolCall(ctx, turn, prepared[idx], emit)
			}(i)
		}
		wg.Wait()
		for _, e := range errs {
			if e != nil {
				return nil, false, false, e
			}
		}
	}

	allTerminate = n > 0
	for _, r := range results {
		if !r.Terminate {
			allTerminate = false
			break
		}
	}
	return results, allTerminate, anyBlocked, nil
}

// maxUnfinishedTurns bounds how many consecutive answer-less turns are continued before the run
// ends anyway, so a model that keeps returning nothing cannot loop until MaxTurns.
const maxUnfinishedTurns = 2

// unfinishedTurnPrompt is the user message that continues a turn which ended without a tool call
// and without an answer; "" when the turn is a real final answer.
func unfinishedTurnPrompt(finishReason, content string) string {
	switch {
	case finishReason == FinishReasonLength:
		return "Your previous response hit the output token limit before it finished. Continue the task now: " +
			"keep your reasoning short, then call the next tool or give your final reply."
	case strings.TrimSpace(content) == "":
		return "Your previous response was empty: no tool call and no reply. Continue the task now: " +
			"call the next tool, or give your final reply to the user."
	}
	return ""
}

func (a *Agent) availableToolNames() string {
	names := make([]string, 0, len(a.toolDefs))
	for _, d := range a.toolDefs {
		names = append(names, d.Name)
	}
	return strings.Join(names, ", ")
}
