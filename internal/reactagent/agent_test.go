package reactagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReActAgentMultiTurnSelfCorrectionAndStreaming(t *testing.T) {
	var turnCounter atomic.Int32

	// Mock OpenAI-compatible SSE server simulating a 3-turn ReAct loop:
	// Turn 1: calls draft_flow with a missing branch -> tool returns validation warning
	// Turn 2: calls fix_flow -> tool succeeds
	// Turn 3: returns final summary
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var reqBody map[string]any
		if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		turn := turnCounter.Add(1)

		switch turn {
		case 1:
			// Stream reasoning + chunked tool_calls arguments
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"reasoning_content":"先构建初步流程..."}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"draft_flow","arguments":"{\"nodes\":3,"}}]}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"hasRejectBranch\":false}"}}]}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":45,"total_tokens":165}}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: [DONE]`)
		case 2:
			// Verify tool result from turn 1 is present in wire messages
			msgs, _ := reqBody["messages"].([]any)
			foundWarn := false
			for _, m := range msgs {
				mm, _ := m.(map[string]any)
				if mm["role"] == "tool" && strings.Contains(fmt.Sprint(mm["content"]), "missing reject branch") {
					foundWarn = true
				}
			}
			if !foundWarn {
				http.Error(w, "missing tool observation from turn 1", http.StatusInternalServerError)
				return
			}
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_2","function":{"name":"draft_flow","arguments":"{\"nodes\":5,\"hasRejectBranch\":true}"}}]}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":180,"completion_tokens":40,"total_tokens":220}}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: [DONE]`)
		default:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"已完成包含审批驳回闭环的 5 节点流程图。"}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"choices":[],"usage":{"prompt_tokens":210,"completion_tokens":20,"total_tokens":230}}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: [DONE]`)
		}
	}))
	defer srv.Close()

	type draftArgs struct {
		Nodes           int  `json:"nodes"`
		HasRejectBranch bool `json:"hasRejectBranch"`
	}

	var latestValidNodes int
	draftTool := NewTypedTool("draft_flow", "Draft flowchart topology", map[string]any{
		"type": "object",
		"properties": map[string]any{
			"nodes":           map[string]any{"type": "integer"},
			"hasRejectBranch": map[string]any{"type": "boolean"},
		},
	}, ModeSequential, func(ctx context.Context, args draftArgs, emit ToolUpdateEmitter) (ToolResult, error) {
		emit(map[string]any{"previewNodes": args.Nodes})
		if !args.HasRejectBranch {
			return ToolResult{
				Content: "WARN: decision node is missing reject branch; please add reject branch.",
			}, nil
		}
		latestValidNodes = args.Nodes
		return ToolResult{
			Content: "OK: flowchart passed quality check (100/100).",
			Data:    args.Nodes,
		}, nil
	})

	streamer := NewProviderStreamer(ProviderConfig{
		Protocol:   "openai_compat",
		BaseURL:    srv.URL + "/v1",
		APIKey:     "tk_test_123",
		HTTPClient: srv.Client(),
	})

	agent, err := New(Config{
		Model:        "deepseek-chat",
		SystemPrompt: "You are a flowchart ReAct agent.",
		Streamer:     streamer,
		Tools:        []ToolSpec{draftTool},
		MaxTurns:     5,
	})
	if err != nil {
		t.Fatalf("New agent: %v", err)
	}

	var events []EventType
	res, err := agent.RunPrompt(context.Background(), nil, "画一个请假审批流程图", func(ev Event) {
		events = append(events, ev.Type)
	})
	if err != nil {
		t.Fatalf("RunPrompt failed: %v", err)
	}
	if res.Turns != 3 {
		t.Fatalf("expected 3 turns, got %d", res.Turns)
	}
	if res.StopReason != StopCompleted {
		t.Fatalf("expected StopCompleted, got %s", res.StopReason)
	}
	if latestValidNodes != 5 {
		t.Fatalf("expected self-corrected nodes=5, got %d", latestValidNodes)
	}
	if res.TotalUsage.TotalTokens != 165+220+230 {
		t.Fatalf("unexpected total tokens: %+v", res.TotalUsage)
	}
	if !strings.Contains(res.FinalText, "审批驳回闭环") {
		t.Fatalf("unexpected final text: %q", res.FinalText)
	}
	if len(events) == 0 {
		t.Fatal("expected streaming lifecycle events")
	}
}

func TestTerminateEarlyAndAnthropicToolGrouping(t *testing.T) {
	var turnCounter atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		turnCounter.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":50,"output_tokens":0}}}`)
		fmt.Fprintln(w, `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"commit_final","input":{}}}`)
		fmt.Fprintln(w, `data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"title\":\"请假审批\"}"}}`)
		fmt.Fprintln(w, `data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":25}}`)
	}))
	defer srv.Close()

	type commitArgs struct {
		Title string `json:"title"`
	}
	commitTool := NewTypedTool("commit_final", "Commit diagram and terminate", nil, ModeSequential,
		func(ctx context.Context, args commitArgs, emit ToolUpdateEmitter) (ToolResult, error) {
			return ToolResult{
				Content:   "Committed: " + args.Title,
				Terminate: true,
			}, nil
		},
	)

	agent, err := New(Config{
		Model:    "claude-sonnet-4-6",
		Streamer: NewProviderStreamer(ProviderConfig{Protocol: "anthropic", BaseURL: srv.URL + "/v1", APIKey: "sk-ant-test"}),
		Tools:    []ToolSpec{commitTool},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	res, err := agent.RunPrompt(context.Background(), nil, "提交", nil)
	if err != nil {
		t.Fatalf("RunPrompt: %v", err)
	}
	if res.Turns != 1 || res.StopReason != StopToolTerminated {
		t.Fatalf("expected 1 turn StopToolTerminated, got turns=%d reason=%s", res.Turns, res.StopReason)
	}
	if turnCounter.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream LLM call due to Terminate=true, got %d", turnCounter.Load())
	}
}

func TestExtractTextToolCallsFallback(t *testing.T) {
	raw := "我将先创建拓扑：\n<tool_call>\n{\"name\":\"build_topology\",\"arguments\":{\"title\":\"支付流程\"}}\n</tool_call>"
	rem, calls := ExtractTextToolCalls(raw)
	if len(calls) != 1 || calls[0].Name != "build_topology" {
		t.Fatalf("expected 1 extracted tool call, got %+v", calls)
	}
	if rem != "我将先创建拓扑：" {
		t.Fatalf("unexpected remaining text: %q", rem)
	}
}

type scriptedStreamer struct {
	turns []func(req StreamRequest) (*StreamResponse, error)
	calls int
}

func (s *scriptedStreamer) StreamTurn(_ context.Context, req StreamRequest, _ func(StreamChunk)) (*StreamResponse, error) {
	i := s.calls
	s.calls++
	if i >= len(s.turns) {
		return &StreamResponse{Message: Message{Role: RoleAssistant, Content: "done"}}, nil
	}
	return s.turns[i](req)
}

func toolCallResponse(finish string, calls ...ToolCall) func(StreamRequest) (*StreamResponse, error) {
	return func(StreamRequest) (*StreamResponse, error) {
		return &StreamResponse{
			Message:      Message{Role: RoleAssistant, ToolCalls: calls},
			Usage:        Usage{PromptTokens: 10, CompletionTokens: 5},
			FinishReason: finish,
		}, nil
	}
}

func TestTruncatedToolCallsAreNotExecuted(t *testing.T) {
	var executed atomic.Int32
	tool := ToolSpec{Name: "draw", Execute: func(context.Context, ToolCall, ToolUpdateEmitter) (ToolResult, error) {
		executed.Add(1)
		return ToolResult{Content: "ok"}, nil
	}}
	var sawTruncationObservation bool
	streamer := &scriptedStreamer{turns: []func(StreamRequest) (*StreamResponse, error){
		toolCallResponse(FinishReasonLength, ToolCall{ID: "c1", Name: "draw", Arguments: json.RawMessage(`{"nodes":[{"id":"a"}]}`)}),
		func(req StreamRequest) (*StreamResponse, error) {
			last := req.Messages[len(req.Messages)-1]
			sawTruncationObservation = last.Role == RoleTool && last.IsError && strings.Contains(last.Content, "output token limit")
			return &StreamResponse{Message: Message{Role: RoleAssistant, Content: "retrying later"}}, nil
		},
	}}
	agent, err := New(Config{Model: "m", Streamer: streamer, Tools: []ToolSpec{tool}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := agent.RunPrompt(context.Background(), nil, "draw", nil)
	if err != nil {
		t.Fatal(err)
	}
	if executed.Load() != 0 {
		t.Fatalf("truncated tool call must not execute, executed %d times", executed.Load())
	}
	if !sawTruncationObservation || res.StopReason != StopCompleted {
		t.Fatalf("expected truncation error observation then completion, saw=%v stop=%s", sawTruncationObservation, res.StopReason)
	}
}

func TestExhaustedBudgetRunsToolLessWrapUpTurn(t *testing.T) {
	var executed atomic.Int32
	tool := ToolSpec{Name: "draw", Execute: func(context.Context, ToolCall, ToolUpdateEmitter) (ToolResult, error) {
		executed.Add(1)
		return ToolResult{Content: "ok"}, nil
	}}
	var wrapUpReq StreamRequest
	streamer := &scriptedStreamer{turns: []func(StreamRequest) (*StreamResponse, error){
		toolCallResponse("", ToolCall{ID: "c1", Name: "draw", Arguments: json.RawMessage(`{}`)}),
		toolCallResponse("", ToolCall{ID: "c2", Name: "draw", Arguments: json.RawMessage(`{}`)}),
		func(req StreamRequest) (*StreamResponse, error) {
			wrapUpReq = req
			// A gateway that ignores tool_choice=none still must not get its call executed.
			return &StreamResponse{Message: Message{Role: RoleAssistant, Content: "drew two parts",
				ToolCalls: []ToolCall{{ID: "c3", Name: "draw"}}}}, nil
		},
	}}
	agent, err := New(Config{Model: "m", Streamer: streamer, Tools: []ToolSpec{tool}, MaxTurns: 2, WrapUpPrompt: "summarize"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := agent.RunPrompt(context.Background(), nil, "draw", nil)
	if err != nil {
		t.Fatal(err)
	}
	last := wrapUpReq.Messages[len(wrapUpReq.Messages)-1]
	if wrapUpReq.ToolChoice != "none" || last.Role != RoleUser || last.Content != "summarize" {
		t.Fatalf("wrap-up turn must disable tools and carry the prompt, got choice=%q last=%+v", wrapUpReq.ToolChoice, last)
	}
	final := res.Messages[len(res.Messages)-1]
	if executed.Load() != 2 || res.StopReason != StopMaxTurns || res.FinalText != "drew two parts" || len(final.ToolCalls) != 0 {
		t.Fatalf("expected 2 tool runs, max_turns stop, wrap-up text and no dangling call; got exec=%d stop=%s text=%q calls=%d",
			executed.Load(), res.StopReason, res.FinalText, len(final.ToolCalls))
	}
}

func TestWrapUpSkippedWhenRunCompletes(t *testing.T) {
	streamer := &scriptedStreamer{turns: []func(StreamRequest) (*StreamResponse, error){
		toolCallResponse("", ToolCall{ID: "c1", Name: "draw", Arguments: json.RawMessage(`{}`)}),
	}}
	tool := ToolSpec{Name: "draw", Execute: func(context.Context, ToolCall, ToolUpdateEmitter) (ToolResult, error) {
		return ToolResult{Content: "ok"}, nil
	}}
	agent, err := New(Config{Model: "m", Streamer: streamer, Tools: []ToolSpec{tool}, MaxTurns: 3, WrapUpPrompt: "summarize"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := agent.RunPrompt(context.Background(), nil, "draw", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.StopReason != StopCompleted || streamer.calls != 2 {
		t.Fatalf("a run that concludes on its own needs no wrap-up turn: stop=%s calls=%d", res.StopReason, streamer.calls)
	}
}

func TestPanickingToolBecomesErrorObservation(t *testing.T) {
	tools := []ToolSpec{
		{Name: "boom", Execute: func(context.Context, ToolCall, ToolUpdateEmitter) (ToolResult, error) {
			var m map[string]int
			m["x"] = 1 // nil map write panics
			return ToolResult{}, nil
		}},
		{Name: "fine", Execute: func(context.Context, ToolCall, ToolUpdateEmitter) (ToolResult, error) {
			return ToolResult{Content: "fine"}, nil
		}},
	}
	streamer := &scriptedStreamer{turns: []func(StreamRequest) (*StreamResponse, error){
		toolCallResponse("tool_calls", ToolCall{ID: "c1", Name: "boom"}, ToolCall{ID: "c2", Name: "fine"}),
	}}
	agent, err := New(Config{Model: "m", Streamer: streamer, Tools: tools, ToolExecution: ModeParallel})
	if err != nil {
		t.Fatal(err)
	}
	var starts []string
	res, err := agent.RunPrompt(context.Background(), nil, "go", func(ev Event) {
		if ev.Type == EventToolExecutionStart {
			starts = append(starts, ev.ToolCallID)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ToolLog) != 2 || !res.ToolLog[0].IsError || res.ToolLog[0].ToolCallID != "c1" || res.ToolLog[1].Content != "fine" {
		t.Fatalf("unexpected tool log: %+v", res.ToolLog)
	}
	if strings.Join(starts, ",") != "c1,c2" {
		t.Fatalf("parallel batch must emit tool starts in source order, got %v", starts)
	}
}

func TestCanceledRunReturnsPartialResultAndUsage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	tool := ToolSpec{Name: "draw", Execute: func(context.Context, ToolCall, ToolUpdateEmitter) (ToolResult, error) {
		cancel()
		return ToolResult{Content: "drawn"}, nil
	}}
	streamer := &scriptedStreamer{turns: []func(StreamRequest) (*StreamResponse, error){
		toolCallResponse("tool_calls", ToolCall{ID: "c1", Name: "draw"}),
	}}
	agent, err := New(Config{Model: "m", Streamer: streamer, Tools: []ToolSpec{tool}})
	if err != nil {
		t.Fatal(err)
	}
	var lastEvent EventType
	res, err := agent.RunPrompt(ctx, nil, "draw", func(ev Event) { lastEvent = ev.Type })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if res == nil || res.StopReason != StopAborted || res.TotalUsage.TotalTokens != 15 || len(res.ToolLog) != 1 {
		t.Fatalf("expected aborted partial result with usage, got %+v", res)
	}
	if lastEvent != EventAgentEnd {
		t.Fatalf("expected agent_end to close the lifecycle, got %s", lastEvent)
	}
}

func TestOpenAIMidStreamErrorIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"partial"}}]}`)
		fmt.Fprintln(w, `data: {"error":{"message":"upstream overloaded","type":"server_error"}}`)
	}))
	defer srv.Close()
	streamer := NewProviderStreamer(ProviderConfig{Protocol: "openai", BaseURL: srv.URL + "/v1", HTTPClient: srv.Client()})
	_, err := streamer.StreamTurn(context.Background(), StreamRequest{Model: "m"}, nil)
	var httpErr *UpstreamHTTPError
	if !errors.As(err, &httpErr) || !strings.Contains(httpErr.Body, "upstream overloaded") {
		t.Fatalf("expected mid-stream error to surface, got %v", err)
	}
}

func TestOversizedResponseIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 50; i++ {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"0123456789"}}]}`)
		}
	}))
	defer srv.Close()
	streamer := NewProviderStreamer(ProviderConfig{Protocol: "openai", BaseURL: srv.URL + "/v1", HTTPClient: srv.Client(), MaxResponseBytes: 256})
	if _, err := streamer.StreamTurn(context.Background(), StreamRequest{Model: "m"}, nil); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("expected ErrResponseTooLarge, got %v", err)
	}
}

func TestThinkSplitterKeepsByteOffsetsForNonASCII(t *testing.T) {
	// U+023A lowercases to a 3-byte rune; offsets computed on a lowered copy would misalign.
	var text, reasoning strings.Builder
	var sp thinkTagSplitter
	onR := func(s string) { reasoning.WriteString(s) }
	onT := func(s string) { text.WriteString(s) }
	for _, chunk := range []string{"ȺȺ<THI", "NK>推理</th", "ink>答案Ⱥ"} {
		sp.push(chunk, onR, onT)
	}
	sp.flush(onR, onT)
	if text.String() != "ȺȺ答案Ⱥ" || reasoning.String() != "推理" {
		t.Fatalf("text=%q reasoning=%q", text.String(), reasoning.String())
	}
}

func TestOpenAICompatReasoningParamsPerVendor(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"reasoning_content":"想"}}]}`)
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer srv.Close()
	streamer := NewProviderStreamer(ProviderConfig{Protocol: "openai", BaseURL: srv.URL + "/v1", HTTPClient: srv.Client()})
	for _, model := range []string{"deepseek-flash", "qwen-plus", "gpt-4o"} {
		if _, err := streamer.StreamTurn(context.Background(), StreamRequest{Model: model, Reasoning: "high"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	thinking, _ := bodies[0]["thinking"].(map[string]any)
	if thinking["type"] != "enabled" || bodies[0]["reasoning_effort"] != "high" {
		t.Fatalf("deepseek must request thinking explicitly, got %v", bodies[0])
	}
	if bodies[1]["enable_thinking"] != true {
		t.Fatalf("qwen must request enable_thinking, got %v", bodies[1])
	}
	if _, ok := bodies[2]["thinking"]; ok || bodies[2]["reasoning_effort"] != nil {
		t.Fatalf("unknown vendors must not receive vendor thinking params, got %v", bodies[2])
	}
}

// Tool images must reach the model without breaking each protocol's message rules: OpenAI forbids
// anything between the tool results of one turn, Anthropic carries images inside tool_result.
func TestToolResultImagesPerProtocol(t *testing.T) {
	const img = "data:image/png;base64,iVBORw0KGgo="
	msgs := []Message{
		{Role: RoleUser, Content: "draw"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "a", Name: "view"}, {ID: "b", Name: "draw"}}},
		{Role: RoleTool, ToolCallID: "a", ToolName: "view", Content: "shot", ImageURLs: []string{img}},
		{Role: RoleTool, ToolCallID: "b", ToolName: "draw", Content: "ok"},
	}

	oa := buildOpenAIMessages("sys", msgs, false)
	roles := make([]string, 0, len(oa))
	for _, m := range oa {
		roles = append(roles, m["role"].(string))
	}
	if strings.Join(roles, ",") != "system,user,assistant,tool,tool,user" {
		t.Fatalf("tool images must follow all tool results as one user message, got %v", roles)
	}
	parts, _ := oa[len(oa)-1]["content"].([]map[string]any)
	if len(parts) != 2 || parts[1]["type"] != "image_url" {
		t.Fatalf("expected text + image parts, got %v", oa[len(oa)-1]["content"])
	}

	_, an := buildAnthropicMessages("sys", msgs)
	results, _ := an[len(an)-1]["content"].([]map[string]any)
	if len(results) != 2 {
		t.Fatalf("expected both tool results in one user message, got %v", an[len(an)-1])
	}
	blocks, _ := results[0]["content"].([]map[string]any)
	if len(blocks) != 2 || blocks[1]["type"] != "image" || results[1]["content"] != "ok" {
		t.Fatalf("expected the screenshot inside its tool_result, got %v", results)
	}
}

// A turn that ends without a tool call and without an answer (the output limit cut off the
// reasoning, or the model returned nothing) is continued instead of ending the run silently,
// but only a bounded number of times in a row.
func TestAnswerlessTurnsAreContinued(t *testing.T) {
	var sawNudge []string
	reasoningOnly := func(finish string) func(StreamRequest) (*StreamResponse, error) {
		return func(req StreamRequest) (*StreamResponse, error) {
			if last := req.Messages[len(req.Messages)-1]; last.Role == RoleUser && last.Content != "do it" {
				sawNudge = append(sawNudge, last.Content)
			}
			for _, m := range req.Messages {
				if m.Role == RoleAssistant && strings.TrimSpace(m.Content) == "" && len(m.ToolCalls) == 0 {
					t.Fatalf("an empty assistant message must not be sent back to the provider")
				}
			}
			return &StreamResponse{Message: Message{Role: RoleAssistant}, FinishReason: finish}, nil
		}
	}
	streamer := &scriptedStreamer{turns: []func(StreamRequest) (*StreamResponse, error){
		reasoningOnly(FinishReasonLength),
		reasoningOnly("stop"),
		func(StreamRequest) (*StreamResponse, error) {
			return &StreamResponse{Message: Message{Role: RoleAssistant, Content: "已完成"}}, nil
		},
	}}
	agent, err := New(Config{Model: "m", Streamer: streamer, MaxTurns: 10})
	if err != nil {
		t.Fatal(err)
	}
	res, err := agent.RunPrompt(context.Background(), nil, "do it", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.FinalText != "已完成" || res.StopReason != StopCompleted || streamer.calls != 3 {
		t.Fatalf("want the answer after two continued turns, got %q stop=%s calls=%d", res.FinalText, res.StopReason, streamer.calls)
	}
	if len(sawNudge) != 1 || !strings.Contains(sawNudge[0], "output token limit") {
		t.Fatalf("the truncated turn must be followed by a continue prompt, saw %q", sawNudge)
	}

	// A model that never answers stops after the bounded retries instead of running to MaxTurns.
	silent := &scriptedStreamer{}
	for range 10 {
		silent.turns = append(silent.turns, func(StreamRequest) (*StreamResponse, error) {
			return &StreamResponse{Message: Message{Role: RoleAssistant}}, nil
		})
	}
	agent, _ = New(Config{Model: "m", Streamer: silent, MaxTurns: 10})
	if _, err := agent.RunPrompt(context.Background(), nil, "do it", nil); err != nil {
		t.Fatal(err)
	}
	if silent.calls != 1+maxUnfinishedTurns {
		t.Fatalf("want %d calls for a silent model, got %d", 1+maxUnfinishedTurns, silent.calls)
	}
}
