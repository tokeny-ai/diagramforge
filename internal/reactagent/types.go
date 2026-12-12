package reactagent

import (
	"encoding/json"
	"time"
)

// Role identifies a conversation participant in an LLM turn.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// ExecutionMode controls whether multi-tool batches execute concurrently or one-by-one.
type ExecutionMode string

const (
	ModeParallel   ExecutionMode = "parallel"
	ModeSequential ExecutionMode = "sequential"
)

// StopReason explains why the ReAct loop terminated.
type StopReason string

const (
	StopCompleted      StopReason = "completed"
	StopToolTerminated StopReason = "tool_terminated"
	StopMaxTurns       StopReason = "max_turns"
	StopBlocked        StopReason = "blocked"
	StopAborted        StopReason = "aborted"
	// StopError means the run ended on a provider or hook error; RunResult still carries the
	// partial transcript and the usage consumed before the failure.
	StopError StopReason = "error"
)

// ToolCall represents a structured tool invocation requested by the model.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ArgsString returns the raw JSON argument string (defaulting to "{}").
func (tc ToolCall) ArgsString() string {
	if len(tc.Arguments) == 0 {
		return "{}"
	}
	return string(tc.Arguments)
}

// Message is the unified multi-provider conversation message representation.
// Modeled after pi-agent-core's AgentMessage -> LLM Message pipeline.
type Message struct {
	Role             Role     `json:"role"`
	Content          string   `json:"content,omitempty"`
	ImageURLs        []string `json:"imageUrls,omitempty"`
	ReasoningContent string   `json:"reasoningContent,omitempty"`
	// ProviderState carries opaque per-protocol data a provider must get back verbatim on the next
	// request (Anthropic thinking signatures, OpenAI Responses reasoning items). Only the streamer
	// that produced it reads it; other protocols ignore it.
	ProviderState json.RawMessage `json:"providerState,omitempty"`
	ToolCalls     []ToolCall      `json:"toolCalls,omitempty"`
	ToolCallID    string          `json:"toolCallId,omitempty"`
	ToolName      string          `json:"toolName,omitempty"`
	IsError       bool            `json:"isError,omitempty"`
	Meta          map[string]any  `json:"meta,omitempty"`
}

// Usage tracks prompt and completion token consumption for a turn or full run.
type Usage struct {
	PromptTokens     int64 `json:"promptTokens"`
	CompletionTokens int64 `json:"completionTokens"`
	TotalTokens      int64 `json:"totalTokens"`
}

// Add accumulates u2 into u.
func (u *Usage) Add(u2 Usage) {
	u.PromptTokens += u2.PromptTokens
	u.CompletionTokens += u2.CompletionTokens
	t := u2.TotalTokens
	if t == 0 {
		t = u2.PromptTokens + u2.CompletionTokens
	}
	u.TotalTokens += t
}

// EventType enumerates lifecycle events emitted during a ReAct Agent run.
type EventType string

const (
	EventAgentStart          EventType = "agent_start"
	EventTurnStart           EventType = "turn_start"
	EventAssistantStart      EventType = "assistant_start"
	EventReasoningDelta      EventType = "reasoning_delta"
	EventTextDelta           EventType = "text_delta"
	EventToolCallDelta       EventType = "tool_call_delta"
	EventAssistantEnd        EventType = "assistant_end"
	EventToolExecutionStart  EventType = "tool_execution_start"
	EventToolExecutionUpdate EventType = "tool_execution_update"
	EventToolExecutionEnd    EventType = "tool_execution_end"
	EventTurnEnd             EventType = "turn_end"
	EventAgentEnd            EventType = "agent_end"
	EventAgentError          EventType = "agent_error"
	// EventCompactionStart / EventCompactionEnd bracket a context compaction (Compaction holds the details).
	EventCompactionStart EventType = "compaction_start"
	EventCompactionEnd   EventType = "compaction_end"
	// EventAssistantRetry: the model call of Turn broke off mid-stream and is being repeated; the
	// partial output streamed so far (text, reasoning, tool call previews in ToolCallIDs) is void.
	EventAssistantRetry EventType = "assistant_retry"
)

// Event carries fine-grained streaming state updates to SSE/WebSocket/UI subscribers.
type Event struct {
	Type        EventType       `json:"type"`
	Turn        int             `json:"turn,omitempty"`
	Delta       string          `json:"delta,omitempty"`
	ToolCallID  string          `json:"toolCallId,omitempty"`
	ToolName    string          `json:"toolName,omitempty"`
	ToolCall    *ToolCall       `json:"toolCall,omitempty"`
	ToolResult  *ToolResult     `json:"toolResult,omitempty"`
	ToolResults []ToolResult    `json:"toolResults,omitempty"`
	UpdateData  any             `json:"updateData,omitempty"`
	Message     *Message        `json:"message,omitempty"`
	Usage       *Usage          `json:"usage,omitempty"`
	DurationMs  int64           `json:"durationMs,omitempty"`
	StopReason  StopReason      `json:"stopReason,omitempty"`
	Compaction  *CompactionInfo `json:"compaction,omitempty"`
	ToolCallIDs []string        `json:"toolCallIds,omitempty"`
	Err         error           `json:"-"`
	ErrorText   string          `json:"error,omitempty"`
	Timestamp   time.Time       `json:"timestamp"`
}

// EventListener receives synchronous lifecycle events from Agent.Run.
type EventListener func(ev Event)

// CompactionInfo describes one context compaction.
type CompactionInfo struct {
	// Reason is "threshold" (estimated context neared the window) or "overflow" (the provider
	// rejected the request as too long).
	Reason string `json:"reason"`
	// TokensBefore / TokensAfter are estimated context sizes around the compaction.
	TokensBefore int `json:"tokensBefore"`
	TokensAfter  int `json:"tokensAfter,omitempty"`
	// Summarized is how many messages were folded into the summary.
	Summarized int `json:"summarized,omitempty"`
	// Fallback is set when the summary call failed and older messages were trimmed mechanically.
	Fallback bool `json:"fallback,omitempty"`
}
