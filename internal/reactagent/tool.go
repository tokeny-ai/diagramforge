package reactagent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// ToolDefinition is the wire-level JSON Schema declaration sent to LLM providers.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ToolResult is the outcome of executing a single ToolCall.
type ToolResult struct {
	ToolCallID string `json:"toolCallId"`
	ToolName   string `json:"toolName"`
	Content    string `json:"content"`
	Data       any    `json:"data,omitempty"`
	IsError    bool   `json:"isError,omitempty"`
	// ImageURLs are images the tool returns to the model (data: or http(s) URLs), e.g. a screenshot.
	// They are sent with the tool result on protocols that support it, otherwise right after it.
	ImageURLs []string `json:"imageUrls,omitempty"`
	// Terminate mirrors pi-agent-core: when all tool calls in a batch return Terminate=true,
	// the ReAct loop finishes immediately without an extra LLM round-trip.
	Terminate bool `json:"terminate,omitempty"`
}

// ToolUpdateEmitter allows a running tool to push intermediate progress/preview events.
type ToolUpdateEmitter func(data any)

// ToolFunc executes a tool invocation.
// Returning a non-nil error converts the result into an IsError=true observation fed back
// to the model so the ReAct loop can self-correct on the next turn (unless context was canceled).
type ToolFunc func(ctx context.Context, call ToolCall, emit ToolUpdateEmitter) (ToolResult, error)

// ToolSpec registers a callable tool with the ReAct Agent.
type ToolSpec struct {
	Name          string
	Description   string
	Parameters    map[string]any
	ExecutionMode ExecutionMode
	Execute       ToolFunc
}

// Definition converts ToolSpec into a provider-agnostic ToolDefinition.
func (t ToolSpec) Definition() ToolDefinition {
	params := t.Parameters
	if params == nil {
		params = map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		}
	}
	return ToolDefinition{
		Name:        t.Name,
		Description: t.Description,
		Parameters:  params,
	}
}

// NewTypedTool builds a strongly-typed ToolSpec using Go generics, automatically sanitizing
// and decoding JSON arguments into T before invoking fn.
func NewTypedTool[T any](
	name string,
	description string,
	parameters map[string]any,
	mode ExecutionMode,
	fn func(ctx context.Context, args T, emit ToolUpdateEmitter) (ToolResult, error),
) ToolSpec {
	return ToolSpec{
		Name:          name,
		Description:   description,
		Parameters:    parameters,
		ExecutionMode: mode,
		Execute: func(ctx context.Context, call ToolCall, emit ToolUpdateEmitter) (ToolResult, error) {
			var parsed T
			if err := ParseToolArgs(call.Arguments, &parsed); err != nil {
				return ToolResult{
					ToolCallID: call.ID,
					ToolName:   name,
					Content:    fmt.Sprintf("Invalid arguments for tool %q: %v. Please fix JSON arguments matching the schema and retry.", name, err),
					IsError:    true,
				}, nil
			}
			res, err := fn(ctx, parsed, emit)
			res.ToolCallID = call.ID
			res.ToolName = name
			if err != nil {
				if ctx.Err() != nil {
					return res, ctx.Err()
				}
				msg := strings.TrimSpace(res.Content)
				if msg == "" {
					msg = fmt.Sprintf("Tool %q execution failed: %v", name, err)
				}
				res.Content = msg
				res.IsError = true
				return res, nil
			}
			return res, nil
		},
	}
}

// ParseToolArgs resiliently decodes LLM tool-call JSON arguments into dst, stripping
// optional markdown code fences or surrounding prose if a model emitted noisy arguments.
func ParseToolArgs(raw json.RawMessage, dst any) error {
	cleaned := NormalizeJSONArguments(raw)
	dec := json.NewDecoder(bytes.NewReader(cleaned))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

// NormalizeJSONArguments cleans raw tool argument bytes into a valid JSON object slice (or "{}" if empty).
func NormalizeJSONArguments(raw []byte) json.RawMessage {
	s := strings.TrimSpace(string(raw))
	s = strings.TrimPrefix(s, "\uFEFF")
	if s == "" || s == "null" {
		return json.RawMessage(`{}`)
	}
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		} else {
			s = strings.TrimPrefix(s, "```json")
			s = strings.TrimPrefix(s, "```")
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	if extracted, ok := extractFirstBalancedJSONObject(s); ok {
		return json.RawMessage(extracted)
	}
	return json.RawMessage(s)
}

func extractFirstBalancedJSONObject(s string) (string, bool) {
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return "", false
	}
	depth := 0
	inStr := false
	esc := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			if esc {
				esc = false
				continue
			}
			if c == '\\' {
				esc = true
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[start : i+1]), true
			}
		}
	}
	return "", false
}

// ExtractTextToolCalls rescues <tool_call>{"name":"...","arguments":{...}}</tool_call> blocks
// emitted in plain assistant content by models/gateways that degrade native function calling.
func ExtractTextToolCalls(content string) (remainingText string, calls []ToolCall) {
	const openTag = "<tool_call>"
	const closeTag = "</tool_call>"
	s := content
	var kept strings.Builder
	idx := 0
	callSeq := 0
	for {
		pos := strings.Index(s[idx:], openTag)
		if pos < 0 {
			kept.WriteString(s[idx:])
			break
		}
		absStart := idx + pos
		kept.WriteString(s[idx:absStart])
		afterOpen := absStart + len(openTag)
		endPos := strings.Index(s[afterOpen:], closeTag)
		if endPos < 0 {
			kept.WriteString(s[absStart:])
			break
		}
		inner := strings.TrimSpace(s[afterOpen : afterOpen+endPos])
		idx = afterOpen + endPos + len(closeTag)

		if objStr, ok := extractFirstBalancedJSONObject(inner); ok {
			var payload struct {
				ID        string          `json:"id"`
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
				Params    json.RawMessage `json:"parameters"`
			}
			if err := json.Unmarshal([]byte(objStr), &payload); err == nil && strings.TrimSpace(payload.Name) != "" {
				callSeq++
				cid := strings.TrimSpace(payload.ID)
				if cid == "" {
					cid = fmt.Sprintf("call_txt_%d", callSeq)
				}
				args := payload.Arguments
				if len(args) == 0 {
					args = payload.Params
				}
				calls = append(calls, ToolCall{
					ID:        cid,
					Name:      strings.TrimSpace(payload.Name),
					Arguments: NormalizeJSONArguments(args),
				})
				continue
			}
		}
		// Not a valid tool_call block; keep original text
		kept.WriteString(s[absStart:idx])
	}
	return strings.TrimSpace(kept.String()), calls
}
