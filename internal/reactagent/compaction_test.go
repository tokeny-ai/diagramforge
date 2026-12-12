package reactagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// funcStreamer answers each model call with the next function; the last one repeats.
type funcStreamer struct {
	steps []func(req StreamRequest, onChunk func(StreamChunk)) (*StreamResponse, error)
	reqs  []StreamRequest
}

func (s *funcStreamer) StreamTurn(_ context.Context, req StreamRequest, onChunk func(StreamChunk)) (*StreamResponse, error) {
	s.reqs = append(s.reqs, req)
	return s.steps[min(len(s.reqs), len(s.steps))-1](req, onChunk)
}

func textStep(text string) func(StreamRequest, func(StreamChunk)) (*StreamResponse, error) {
	return func(StreamRequest, func(StreamChunk)) (*StreamResponse, error) {
		return &StreamResponse{Message: Message{Role: RoleAssistant, Content: text}}, nil
	}
}

func callStep(id string, usage int64) func(StreamRequest, func(StreamChunk)) (*StreamResponse, error) {
	return func(StreamRequest, func(StreamChunk)) (*StreamResponse, error) {
		return &StreamResponse{
			Message: Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: id, Name: "big", Arguments: json.RawMessage(`{}`)}}},
			Usage:   Usage{PromptTokens: usage, CompletionTokens: 10},
		}, nil
	}
}

func bigTool(size int) ToolSpec {
	return ToolSpec{Name: "big", Execute: func(context.Context, ToolCall, ToolUpdateEmitter) (ToolResult, error) {
		return ToolResult{Content: strings.Repeat("x", size)}, nil
	}}
}

// checkTranscript fails when a tool result lost its call or two user messages are adjacent.
func checkTranscript(t *testing.T, msgs []Message) {
	t.Helper()
	calls := map[string]bool{}
	for i, m := range msgs {
		for _, tc := range m.ToolCalls {
			calls[tc.ID] = true
		}
		if m.Role == RoleTool && !calls[m.ToolCallID] {
			t.Fatalf("message %d: tool result %s without its call", i, m.ToolCallID)
		}
		if i > 0 && m.Role == RoleUser && msgs[i-1].Role == RoleUser {
			t.Fatalf("messages %d-%d: two user messages in a row", i-1, i)
		}
	}
}

func TestThresholdCompactionSummarizesOlderTurns(t *testing.T) {
	s := &funcStreamer{}
	var summaryReq StreamRequest
	s.steps = append(s.steps,
		callStep("c1", 100), callStep("c2", 3000), callStep("c3", 6000),
		func(req StreamRequest, _ func(StreamChunk)) (*StreamResponse, error) {
			summaryReq = req
			return &StreamResponse{Message: Message{Content: "## Goal\ndraw"}, Usage: Usage{PromptTokens: 7, CompletionTokens: 3}}, nil
		},
		textStep("done"),
	)
	var compactions []CompactionInfo
	agent, _ := New(Config{
		Model: "m", Streamer: s, Tools: []ToolSpec{bigTool(15000)}, MaxTurns: 10,
		Compaction: CompactionConfig{ContextWindow: 12000, ReserveTokens: 2000, KeepRecentTokens: 2500},
	})
	res, err := agent.Run(context.Background(), []Message{{Role: RoleUser, Content: "画一个订单系统"}}, func(ev Event) {
		if ev.Type == EventCompactionEnd {
			compactions = append(compactions, *ev.Compaction)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(compactions) != 1 || compactions[0].Reason != "threshold" || compactions[0].Fallback || compactions[0].Summarized == 0 {
		t.Fatalf("expected one threshold compaction, got %+v", compactions)
	}
	if summaryReq.SystemPrompt != summarizationSystemPrompt || len(summaryReq.Tools) != 0 || !strings.Contains(summaryReq.Messages[0].Content, "[User]: 画一个订单系统") {
		t.Fatalf("summary call must be tool-less and see the serialized transcript")
	}
	after := s.reqs[len(s.reqs)-1].Messages
	if !isSummary(after[0]) || !strings.Contains(after[0].Content, "## Goal") || !strings.Contains(after[0].Content, "<original_request>\n画一个订单系统") {
		t.Fatalf("the next call must start with the summary and the verbatim request, got %.200s", after[0].Content)
	}
	checkTranscript(t, after)
	if res.TotalUsage.PromptTokens != 100+3000+6000+7 {
		t.Fatalf("the summary call must be billed, got %+v", res.TotalUsage)
	}
}

func isSummary(m Message) bool { return m.Meta[summaryMetaKey] == true }

func TestOverflowCompactsOnceAndRetries(t *testing.T) {
	overflow := &contextOverflowError{err: errors.New("HTTP 400: maximum context length exceeded")}
	s := &funcStreamer{}
	s.steps = append(s.steps,
		callStep("c1", 100), callStep("c2", 100), callStep("c3", 100),
		func(StreamRequest, func(StreamChunk)) (*StreamResponse, error) { return nil, overflow },
		textStep("## Goal\nsummary"),
		textStep("done"),
	)
	var reasons []string
	agent, _ := New(Config{Model: "m", Streamer: s, Tools: []ToolSpec{bigTool(30000)}, MaxTurns: 10})
	res, err := agent.Run(context.Background(), []Message{{Role: RoleUser, Content: "go"}}, func(ev Event) {
		if ev.Type == EventCompactionStart {
			reasons = append(reasons, ev.Compaction.Reason)
		}
	})
	if err != nil || res.FinalText != "done" {
		t.Fatalf("overflow must be recovered by compaction, err=%v final=%q", err, res.FinalText)
	}
	if len(reasons) != 1 || reasons[0] != "overflow" {
		t.Fatalf("expected one overflow compaction, got %v", reasons)
	}
	checkTranscript(t, s.reqs[len(s.reqs)-1].Messages)
}

func TestOverflowWithNothingToCompactFails(t *testing.T) {
	overflow := &contextOverflowError{err: errors.New("prompt is too long")}
	s := &funcStreamer{steps: []func(StreamRequest, func(StreamChunk)) (*StreamResponse, error){
		func(StreamRequest, func(StreamChunk)) (*StreamResponse, error) { return nil, overflow },
	}}
	agent, _ := New(Config{Model: "m", Streamer: s, MaxTurns: 3})
	if _, err := agent.Run(context.Background(), []Message{{Role: RoleUser, Content: "go"}}, nil); !errors.Is(err, ErrContextOverflow) {
		t.Fatalf("expected the overflow to surface, got %v", err)
	}
	if len(s.reqs) != 1 {
		t.Fatalf("no retry without anything to shrink, got %d calls", len(s.reqs))
	}
}

func TestSummaryFailureFallsBackToTrimming(t *testing.T) {
	s := &funcStreamer{}
	s.steps = append(s.steps,
		callStep("c1", 100), callStep("c2", 100), callStep("c3", 9000),
		func(StreamRequest, func(StreamChunk)) (*StreamResponse, error) {
			return nil, errors.New("summary model down")
		},
		textStep("done"),
	)
	var info *CompactionInfo
	agent, _ := New(Config{
		Model: "m", Streamer: s, Tools: []ToolSpec{bigTool(15000)}, MaxTurns: 10,
		Compaction: CompactionConfig{ContextWindow: 12000, ReserveTokens: 2000, KeepRecentTokens: 2500},
	})
	res, err := agent.Run(context.Background(), []Message{{Role: RoleUser, Content: "go"}}, func(ev Event) {
		if ev.Type == EventCompactionEnd {
			info = ev.Compaction
		}
	})
	if err != nil || res.FinalText != "done" || info == nil || !info.Fallback {
		t.Fatalf("a failed summary must not stop the run: err=%v info=%+v", err, info)
	}
	checkTranscript(t, s.reqs[len(s.reqs)-1].Messages)
}

func TestOnlyRecentImagesAreKept(t *testing.T) {
	msgs := []Message{
		{Role: RoleTool, Content: "a", ImageURLs: []string{"i1", "i2"}},
		{Role: RoleUser, Content: "user picture", ImageURLs: []string{"u1"}},
		{Role: RoleTool, Content: "b", ImageURLs: []string{"i3"}},
		{Role: RoleTool, Content: "c", ImageURLs: []string{"i4"}},
	}
	pruneOldImages(msgs, 2)
	if len(msgs[0].ImageURLs) != 0 || !strings.Contains(msgs[0].Content, "2 earlier image(s) omitted") ||
		len(msgs[1].ImageURLs) != 1 || len(msgs[2].ImageURLs) != 1 || len(msgs[3].ImageURLs) != 1 {
		t.Fatalf("expected the 2 newest tool images and every user image kept, got %+v", msgs)
	}
}

func TestMidStreamFailureIsRetriedWithNotice(t *testing.T) {
	broken := errors.New("connection reset mid-stream")
	s := &funcStreamer{}
	s.steps = append(s.steps,
		func(_ StreamRequest, onChunk func(StreamChunk)) (*StreamResponse, error) {
			onChunk(StreamChunk{Type: ChunkTextDelta, Text: "先画"})
			onChunk(StreamChunk{Type: ChunkToolCallDelta, ToolCallID: "lost_1", ToolName: "big"})
			return nil, broken
		},
		textStep("done"),
	)
	var retries []Event
	agent, _ := New(Config{
		Model: "m", Streamer: s, MaxTurns: 3, MaxStreamRetries: 1,
		IsRetryable: func(err error) bool { return errors.Is(err, broken) },
	})
	res, err := agent.Run(context.Background(), []Message{{Role: RoleUser, Content: "go"}}, func(ev Event) {
		if ev.Type == EventAssistantRetry {
			retries = append(retries, ev)
		}
	})
	if err != nil || res.FinalText != "done" {
		t.Fatalf("expected the broken call to be repeated, err=%v", err)
	}
	if len(retries) != 1 || fmt.Sprint(retries[0].ToolCallIDs) != "[lost_1]" {
		t.Fatalf("expected one retry notice naming the abandoned tool call, got %+v", retries)
	}

	// Not retryable, or out of retries: the error surfaces.
	s2 := &funcStreamer{steps: s.steps[:1]}
	agent2, _ := New(Config{Model: "m", Streamer: s2, MaxTurns: 3, MaxStreamRetries: 1, IsRetryable: func(error) bool { return false }})
	if _, err := agent2.Run(context.Background(), []Message{{Role: RoleUser, Content: "go"}}, nil); !errors.Is(err, broken) {
		t.Fatalf("non-retryable failure must surface, got %v", err)
	}
}
