package reactagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// recordingServer serves body for every request and records the decoded request bodies.
type recordingServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
}

func newRecordingServer(t *testing.T, contentType string, respond func(n int) string) *recordingServer {
	t.Helper()
	rs := &recordingServer{}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		rs.mu.Lock()
		rs.bodies = append(rs.bodies, body)
		n := len(rs.bodies)
		rs.mu.Unlock()
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, respond(n))
	}))
	t.Cleanup(rs.Close)
	return rs
}

func (rs *recordingServer) body(i int) map[string]any {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.bodies[i]
}

func (rs *recordingServer) count() int {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return len(rs.bodies)
}

func sseLines(events ...string) string {
	var b strings.Builder
	for _, ev := range events {
		b.WriteString("data: " + ev + "\n\n")
	}
	return b.String()
}

var weatherTool = ToolDefinition{Name: "get_weather", Description: "weather", Parameters: map[string]any{"type": "object"}}

func TestAnthropicThinkingRequestSignatureAndReplay(t *testing.T) {
	first := "event: message_start\r\n" +
		`data:{"type":"message_start","message":{"usage":{"input_tokens":12,"output_tokens":1}}}` + "\r\n\r\n" +
		sseLines(
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Need the "}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"weather."}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-abc"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque=="}}`,
			`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_9","name":"get_weather","input":{}}}`,
			`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"city\":\"Paris\"}"}}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":30}}`,
			`{"type":"message_stop"}`,
		)
	final := sseLines(
		`{"type":"message_start","message":{"usage":{"input_tokens":40}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Sunny."}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
	)
	srv := newRecordingServer(t, "text/event-stream", func(n int) string {
		if n == 1 {
			return first
		}
		return final
	})
	streamer := NewProviderStreamer(ProviderConfig{Protocol: "anthropic", BaseURL: srv.URL, HTTPClient: srv.Client()})
	req := StreamRequest{
		Model:        "claude-sonnet-4-5",
		SystemPrompt: "sys",
		Messages:     []Message{{Role: RoleUser, Content: "weather?"}},
		Tools:        []ToolDefinition{weatherTool},
		ToolChoice:   "required",
		MaxTokens:    1000,
		Temperature:  0.7,
		Reasoning:    "high",
	}
	resp, err := streamer.StreamTurn(context.Background(), req, nil)
	if err != nil {
		t.Fatal(err)
	}

	body := srv.body(0)
	thinking, _ := body["thinking"].(map[string]any)
	if thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(8192) {
		t.Fatalf("thinking config: %v", body["thinking"])
	}
	if body["max_tokens"] != float64(8192+4096) {
		t.Fatalf("max_tokens must leave room beyond the budget, got %v", body["max_tokens"])
	}
	if _, ok := body["temperature"]; ok {
		t.Fatalf("temperature is incompatible with thinking: %v", body)
	}
	if tc, _ := body["tool_choice"].(map[string]any); tc["type"] != "auto" {
		t.Fatalf("forced tool use is incompatible with thinking, got %v", body["tool_choice"])
	}
	sys, _ := body["system"].([]any)
	if len(sys) != 1 || sys[0].(map[string]any)["cache_control"] == nil {
		t.Fatalf("system must be one cached block, got %v", body["system"])
	}
	tools, _ := body["tools"].([]any)
	if tools[len(tools)-1].(map[string]any)["cache_control"] == nil {
		t.Fatalf("last tool must carry cache_control, got %v", tools)
	}

	if resp.Message.ReasoningContent != "Need the weather." || len(resp.Message.ToolCalls) != 1 || resp.FinishReason != "tool_use" {
		t.Fatalf("unexpected message %+v finish=%q", resp.Message, resp.FinishReason)
	}
	var state providerState
	if err := json.Unmarshal(resp.Message.ProviderState, &state); err != nil || state.Anthropic == nil || len(state.Anthropic.Thinking) != 2 {
		t.Fatalf("provider state %s (%v)", resp.Message.ProviderState, err)
	}
	if b := state.Anthropic.Thinking[0]; b.Thinking != "Need the weather." || b.Signature != "sig-abc" {
		t.Fatalf("thinking block %+v", b)
	}

	req.Messages = append(req.Messages, resp.Message, Message{Role: RoleTool, ToolCallID: "toolu_9", ToolName: "get_weather", Content: "sunny"})
	if _, err := streamer.StreamTurn(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	msgs, _ := srv.body(1)["messages"].([]any)
	assistant, _ := msgs[1].(map[string]any)["content"].([]any)
	if len(assistant) != 3 {
		t.Fatalf("expected thinking, redacted_thinking, tool_use; got %v", assistant)
	}
	b0, b1, b2 := assistant[0].(map[string]any), assistant[1].(map[string]any), assistant[2].(map[string]any)
	if b0["type"] != "thinking" || b0["signature"] != "sig-abc" || b0["thinking"] != "Need the weather." ||
		b1["type"] != "redacted_thinking" || b1["data"] != "opaque==" || b2["type"] != "tool_use" {
		t.Fatalf("replayed blocks out of order or incomplete: %v", assistant)
	}
	if srv.body(1)["thinking"] == nil {
		t.Fatalf("thinking must stay on while the tool loop has signed blocks")
	}

	// An open tool loop whose assistant message has no thinking blocks (another provider produced
	// it) cannot be continued with thinking on.
	foreign := req
	foreign.Messages = []Message{
		{Role: RoleUser, Content: "weather?"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "x", Name: "get_weather"}}},
		{Role: RoleTool, ToolCallID: "x", Content: "sunny"},
	}
	if body := buildAnthropicRequest(foreign); body["thinking"] != nil || body["temperature"] != 0.7 {
		t.Fatalf("thinking must be off for a foreign tool loop, got %v", body)
	}
}

func TestAnthropicToolChoiceNoneKeepsTools(t *testing.T) {
	body := buildAnthropicRequest(StreamRequest{Model: "claude-sonnet-4-5", Tools: []ToolDefinition{weatherTool}, ToolChoice: "none", Reasoning: "low"})
	if body["tools"] == nil || body["tool_choice"].(map[string]any)["type"] != "none" {
		t.Fatalf("none must keep tool definitions, got %v", body)
	}
	if body["thinking"].(map[string]any)["budget_tokens"] != 2048 {
		t.Fatalf("low budget, got %v", body["thinking"])
	}
	if body := buildAnthropicRequest(StreamRequest{Model: "claude-3-5-sonnet", Reasoning: "max"}); body["thinking"] != nil {
		t.Fatalf("models without extended thinking must not get it, got %v", body)
	}
}

func TestAnthropicCacheTokensCountAsPrompt(t *testing.T) {
	srv := newRecordingServer(t, "text/event-stream", func(int) string {
		return sseLines(
			`{"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":100,"cache_creation_input_tokens":50,"output_tokens":1}}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
			`{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":7}}`,
			`{"type":"message_stop"}`,
		)
	})
	resp, err := NewProviderStreamer(ProviderConfig{Protocol: "anthropic", BaseURL: srv.URL, HTTPClient: srv.Client()}).
		StreamTurn(context.Background(), StreamRequest{Model: "claude-sonnet-4-5"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Usage != (Usage{PromptTokens: 160, CompletionTokens: 7, TotalTokens: 167}) || resp.FinishReason != FinishReasonLength {
		t.Fatalf("usage %+v finish %q", resp.Usage, resp.FinishReason)
	}
}

// stallServer writes head, then stalls until the client goes away.
func stallServer(t *testing.T, contentType, head string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, head)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestIdleTimeoutAbortsStalledStreams(t *testing.T) {
	cases := []struct {
		protocol, contentType, head string
	}{
		{"openai", "text/event-stream", sseLines(`{"choices":[{"delta":{"content":"par"}}]}`)},
		{"anthropic", "text/event-stream", sseLines(`{"type":"message_start","message":{"usage":{"input_tokens":3}}}`)},
		{"openai_responses", "text/event-stream", sseLines(`{"type":"response.output_text.delta","delta":"par"}`)},
		{"ollama", "application/x-ndjson", `{"message":{"content":"par"}}` + "\n"},
		{"openai", "text/event-stream", ""},
	}
	for _, tc := range cases {
		srv := stallServer(t, tc.contentType, tc.head)
		streamer := NewProviderStreamer(ProviderConfig{Protocol: tc.protocol, BaseURL: srv.URL + "/v1", HTTPClient: srv.Client(), IdleTimeout: 50 * time.Millisecond})
		start := time.Now()
		_, err := streamer.StreamTurn(context.Background(), StreamRequest{Model: "m"}, nil)
		if !errors.Is(err, ErrStreamIdle) || errors.Is(err, context.Canceled) {
			t.Fatalf("%s: expected ErrStreamIdle only, got %v", tc.protocol, err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("%s: idle abort took %s", tc.protocol, elapsed)
		}
	}
}

func TestIdleTimeoutLeavesSteadyStreamsAlone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, part := range []string{"a", "b", "c", "d"} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", part)
			w.(http.Flusher).Flush()
			time.Sleep(30 * time.Millisecond)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	streamer := NewProviderStreamer(ProviderConfig{Protocol: "openai", BaseURL: srv.URL, HTTPClient: srv.Client(), IdleTimeout: 80 * time.Millisecond})
	// A slow consumer is not upstream silence.
	resp, err := streamer.StreamTurn(context.Background(), StreamRequest{Model: "m"}, func(StreamChunk) { time.Sleep(100 * time.Millisecond) })
	if err != nil || resp.Message.Content != "abcd" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
}

func TestOpenAISSEEdgeCases(t *testing.T) {
	long := strings.Repeat("x", 200*1024)
	stream := ": keep-alive\r\n\r\n" +
		"event: message\r\n" +
		`data:{"choices":[{"delta":{"content":"he"}}]}` + "\r\n\r\n" +
		"data: {\"choices\":[{\"delta\":\r\n" +
		"data: {\"content\":\"llo\"}}]}\r\n\r\n" +
		`data: {"choices":[{"delta":{"content":"` + long + `"}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		`data: {"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":4,"total_tokens":15}}`
	srv := newRecordingServer(t, "text/event-stream", func(int) string { return stream })
	resp, err := NewProviderStreamer(ProviderConfig{Protocol: "openai", BaseURL: srv.URL, HTTPClient: srv.Client()}).
		StreamTurn(context.Background(), StreamRequest{Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.Content != "hello"+long || resp.FinishReason != "stop" {
		t.Fatalf("content len %d finish %q", len(resp.Message.Content), resp.FinishReason)
	}
	if resp.Usage != (Usage{PromptTokens: 11, CompletionTokens: 4, TotalTokens: 15}) {
		t.Fatalf("usage %+v", resp.Usage)
	}

	small := newRecordingServer(t, "text/event-stream", func(int) string {
		return `data: {"choices":[{"delta":{"content":"` + long + `"},"finish_reason":"stop"}]}` + "\n\n"
	})
	_, err = NewProviderStreamer(ProviderConfig{Protocol: "openai", BaseURL: small.URL, HTTPClient: small.Client(), MaxResponseBytes: 64 * 1024}).
		StreamTurn(context.Background(), StreamRequest{Model: "m"}, nil)
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("a line beyond the response cap must fail loudly, got %v", err)
	}
}

func TestStreamsCutBeforeCompletionAreUnexpectedEOF(t *testing.T) {
	cases := []struct {
		protocol, contentType, body string
	}{
		{"openai", "text/event-stream", sseLines(`{"choices":[{"delta":{"content":"par"}}]}`)},
		{"anthropic", "text/event-stream", sseLines(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"par"}}`)},
		{"openai_responses", "text/event-stream", sseLines(`{"type":"response.output_text.delta","delta":"par"}`)},
		{"ollama", "application/x-ndjson", `{"message":{"content":"par"},"done":false}` + "\n"},
	}
	for _, tc := range cases {
		srv := newRecordingServer(t, tc.contentType, func(int) string { return tc.body })
		_, err := NewProviderStreamer(ProviderConfig{Protocol: tc.protocol, BaseURL: srv.URL, HTTPClient: srv.Client()}).
			StreamTurn(context.Background(), StreamRequest{Model: "m"}, nil)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("%s: expected io.ErrUnexpectedEOF, got %v", tc.protocol, err)
		}
	}

	// A finish_reason without [DONE] is a complete answer.
	srv := newRecordingServer(t, "text/event-stream", func(int) string {
		return sseLines(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"length"}]}`)
	})
	resp, err := NewProviderStreamer(ProviderConfig{Protocol: "openai", BaseURL: srv.URL, HTTPClient: srv.Client()}).
		StreamTurn(context.Background(), StreamRequest{Model: "m"}, nil)
	if err != nil || resp.FinishReason != FinishReasonLength {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
}

func TestOpenAIToolCallsSharingIndexZero(t *testing.T) {
	srv := newRecordingServer(t, "text/event-stream", func(int) string {
		return sseLines(
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"get_weather","arguments":"{\"city\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Paris\"}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"b","function":{"name":"get_time","arguments":"{}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"c","function":{"name":"get_date","arguments":"{\"d\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"1}"}}]},"finish_reason":"tool_calls"}]}`,
			`[DONE]`,
		)
	})
	resp, err := NewProviderStreamer(ProviderConfig{Protocol: "openai", BaseURL: srv.URL, HTTPClient: srv.Client()}).
		StreamTurn(context.Background(), StreamRequest{Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := resp.Message.ToolCalls
	if len(got) != 3 || got[0].ID != "a" || string(got[0].Arguments) != `{"city":"Paris"}` ||
		got[1].ID != "b" || got[1].Name != "get_time" || got[2].ID != "c" || string(got[2].Arguments) != `{"d":1}` {
		t.Fatalf("tool calls %+v", got)
	}
}

func TestResponsesStreamParsing(t *testing.T) {
	srv := newRecordingServer(t, "text/event-stream", func(int) string {
		return "event: response.created\n" + `data: {"type":"response.created","response":{"status":"in_progress"}}` + "\n\n" +
			sseLines(
				`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1"}}`,
				`{"type":"response.reasoning_summary_part.added","output_index":0,"summary_index":0}`,
				`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"Plan"}`,
				`{"type":"response.reasoning_summary_part.added","output_index":0,"summary_index":1}`,
				`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":1,"delta":"Act"}`,
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"enc"}}`,
				`{"type":"response.output_text.delta","output_index":1,"delta":"Checking."}`,
				`{"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":""}}`,
				`{"type":"response.function_call_arguments.delta","output_index":2,"delta":"{\"city\":"}`,
				`{"type":"response.function_call_arguments.delta","output_index":2,"delta":"\"Oslo\"}"}`,
				`{"type":"response.output_item.done","output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Oslo\"}"}}`,
				`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":20,"output_tokens":9,"total_tokens":29}}}`,
			)
	})
	var chunks []StreamChunk
	resp, err := NewProviderStreamer(ProviderConfig{Protocol: "openai_responses", BaseURL: srv.URL + "/v1", HTTPClient: srv.Client()}).
		StreamTurn(context.Background(), StreamRequest{Model: "gpt-5", Reasoning: "high"}, func(c StreamChunk) { chunks = append(chunks, c) })
	if err != nil {
		t.Fatal(err)
	}
	m := resp.Message
	if m.Content != "Checking." || m.ReasoningContent != "Plan\n\nAct" || resp.FinishReason != "stop" {
		t.Fatalf("message %+v finish %q", m, resp.FinishReason)
	}
	if len(m.ToolCalls) != 1 || m.ToolCalls[0].ID != "call_1" || m.ToolCalls[0].Name != "get_weather" || string(m.ToolCalls[0].Arguments) != `{"city":"Oslo"}` {
		t.Fatalf("tool calls %+v", m.ToolCalls)
	}
	if resp.Usage != (Usage{PromptTokens: 20, CompletionTokens: 9, TotalTokens: 29}) {
		t.Fatalf("usage %+v", resp.Usage)
	}
	var state providerState
	if json.Unmarshal(m.ProviderState, &state) != nil || state.Responses == nil || len(state.Responses.Reasoning) != 1 ||
		!strings.Contains(string(state.Responses.Reasoning[0]), `"encrypted_content":"enc"`) {
		t.Fatalf("provider state %s", m.ProviderState)
	}
	if len(chunks) == 0 {
		t.Fatal("expected streamed chunks")
	}

	incomplete := newRecordingServer(t, "text/event-stream", func(int) string {
		return sseLines(`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`)
	})
	resp, err = NewProviderStreamer(ProviderConfig{Protocol: "openai_responses", BaseURL: incomplete.URL, HTTPClient: incomplete.Client()}).
		StreamTurn(context.Background(), StreamRequest{Model: "gpt-5"}, nil)
	if err != nil || resp.FinishReason != FinishReasonLength {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}

	failed := newRecordingServer(t, "text/event-stream", func(int) string {
		return sseLines(`{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"boom"}}}`)
	})
	_, err = NewProviderStreamer(ProviderConfig{Protocol: "openai_responses", BaseURL: failed.URL, HTTPClient: failed.Client()}).
		StreamTurn(context.Background(), StreamRequest{Model: "gpt-5"}, nil)
	var httpErr *UpstreamHTTPError
	if !errors.As(err, &httpErr) || !strings.Contains(httpErr.Body, "boom") {
		t.Fatalf("expected failed response to surface, got %v", err)
	}
}

func TestResponsesRequestShape(t *testing.T) {
	const img = "data:image/png;base64,iVBORw0KGgo="
	state, _ := json.Marshal(providerState{Responses: &responsesState{Reasoning: []json.RawMessage{
		json.RawMessage(`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"enc"}`),
		json.RawMessage(`{"type":"reasoning","id":"rs_2","summary":[]}`),
	}}})
	foreign, _ := json.Marshal(providerState{Anthropic: &anthropicState{Thinking: []anthropicThinkingBlock{{Type: "thinking", Thinking: "x", Signature: "s"}}}})
	req := StreamRequest{
		Model:        "gpt-5",
		SystemPrompt: "be brief",
		Messages: []Message{
			{Role: RoleUser, Content: "look", ImageURLs: []string{img}},
			{Role: RoleAssistant, Content: "Checking.", ProviderState: state, ToolCalls: []ToolCall{{ID: "call_1", Name: "get_weather", Arguments: json.RawMessage(`{"city":"Oslo"}`)}}},
			{Role: RoleTool, ToolCallID: "call_1", ToolName: "get_weather", Content: "cold", ImageURLs: []string{img}},
			{Role: RoleAssistant, Content: "Cold.", ProviderState: foreign},
		},
		Tools:      []ToolDefinition{weatherTool},
		ToolChoice: "required",
		MaxTokens:  500,
		Reasoning:  "max",
	}
	body := buildResponsesRequest(req, false)
	if body["instructions"] != "be brief" || body["max_output_tokens"] != 500 || body["store"] != false || body["tool_choice"] != "required" {
		t.Fatalf("body %v", body)
	}
	if r := body["reasoning"].(map[string]any); r["effort"] != "high" {
		t.Fatalf("reasoning %v", r)
	}
	if inc := body["include"].([]string); len(inc) != 1 || inc[0] != "reasoning.encrypted_content" {
		t.Fatalf("include %v", inc)
	}
	tool := body["tools"].([]map[string]any)[0]
	if tool["type"] != "function" || tool["name"] != "get_weather" || tool["strict"] != false {
		t.Fatalf("tool %v", tool)
	}

	raw, _ := json.Marshal(body["input"])
	var input []map[string]any
	_ = json.Unmarshal(raw, &input)
	var kinds []string
	for _, item := range input {
		kind, _ := item["type"].(string)
		if role, ok := item["role"].(string); ok {
			kind += ":" + role
		}
		kinds = append(kinds, kind)
	}
	want := "message:user,reasoning,message:assistant,function_call,function_call_output,message:user,message:assistant"
	if strings.Join(kinds, ",") != want {
		t.Fatalf("input order\n got %s\nwant %s", strings.Join(kinds, ","), want)
	}
	if input[1]["id"] != "rs_1" {
		t.Fatalf("stateless requests replay only encrypted reasoning, got %v", input[1])
	}
	userParts := input[0]["content"].([]any)
	if userParts[0].(map[string]any)["type"] != "input_text" || userParts[1].(map[string]any)["image_url"] != img {
		t.Fatalf("user parts %v", userParts)
	}
	if out := input[2]["content"].([]any)[0].(map[string]any); out["type"] != "output_text" || out["text"] != "Checking." {
		t.Fatalf("assistant content %v", out)
	}
	if fc := input[3]; fc["call_id"] != "call_1" || fc["name"] != "get_weather" || fc["arguments"] != `{"city":"Oslo"}` {
		t.Fatalf("function_call %v", fc)
	}
	if fo := input[4]; fo["call_id"] != "call_1" || fo["output"] != "cold" {
		t.Fatalf("function_call_output %v", fo)
	}
	if parts := input[5]["content"].([]any); len(parts) != 2 || parts[1].(map[string]any)["type"] != "input_image" {
		t.Fatalf("tool images %v", parts)
	}

	// Without a reasoning level the request is stored, so id-only reasoning items replay too.
	req.Reasoning = ""
	body = buildResponsesRequest(req, true)
	if _, ok := body["store"]; ok || body["reasoning"] != nil {
		t.Fatalf("no reasoning config expected, got %v", body)
	}
	if n := len(body["input"].([]any)); n != 8 {
		t.Fatalf("expected both reasoning items replayed, got %d items", n)
	}
}

func TestContextOverflowSkipsDowngradeRetry(t *testing.T) {
	cases := []struct {
		protocol, body string
		attempts       int
	}{
		{"openai", `{"error":{"message":"This model's maximum context length is 8192 tokens","code":"context_length_exceeded"}}`, 1},
		{"openai_responses", `{"error":{"message":"Your input exceeds the context window of this model.","code":"context_length_exceeded"}}`, 1},
		{"anthropic", `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`, 1},
		{"openai", `{"error":{"message":"unknown parameter: stream_options"}}`, 2},
	}
	for _, tc := range cases {
		var attempts int
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			attempts++
			mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, tc.body)
		}))
		_, err := NewProviderStreamer(ProviderConfig{Protocol: tc.protocol, BaseURL: srv.URL, HTTPClient: srv.Client()}).
			StreamTurn(context.Background(), StreamRequest{Model: "m"}, nil)
		srv.Close()
		overflow := tc.attempts == 1
		if errors.Is(err, ErrContextOverflow) != overflow || attempts != tc.attempts {
			t.Fatalf("%s %s: overflow=%v attempts=%d err=%v", tc.protocol, tc.body, errors.Is(err, ErrContextOverflow), attempts, err)
		}
	}
}

func TestOllamaCallIDsAreUniqueAcrossTurns(t *testing.T) {
	srv := newRecordingServer(t, "application/x-ndjson", func(int) string {
		return `{"message":{"tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Rome"}}}]},"done":false}` + "\n" +
			`{"message":{"content":""},"done":true,"done_reason":"stop","prompt_eval_count":8,"eval_count":5}`
	})
	streamer := NewProviderStreamer(ProviderConfig{Protocol: "ollama", BaseURL: srv.URL, HTTPClient: srv.Client()})
	first, err := streamer.StreamTurn(context.Background(), StreamRequest{Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := streamer.StreamTurn(context.Background(), StreamRequest{Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Message.ToolCalls[0].ID == second.Message.ToolCalls[0].ID {
		t.Fatalf("tool call ids repeat across turns: %s", first.Message.ToolCalls[0].ID)
	}
	if first.Usage != (Usage{PromptTokens: 8, CompletionTokens: 5, TotalTokens: 13}) || first.FinishReason != "stop" {
		t.Fatalf("usage %+v finish %q", first.Usage, first.FinishReason)
	}
}
