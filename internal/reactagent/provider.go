package reactagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// DefaultMaxUpstreamBytes caps a single upstream LLM HTTP response stream (4 MiB) against OOM.
const DefaultMaxUpstreamBytes = 4 * 1024 * 1024

// StreamChunkType identifies low-level streaming chunks from a ModelStreamer.
type StreamChunkType string

const (
	ChunkReasoningDelta StreamChunkType = "reasoning_delta"
	ChunkTextDelta      StreamChunkType = "text_delta"
	ChunkToolCallDelta  StreamChunkType = "tool_call_delta"
)

// StreamChunk is emitted incrementally while an LLM response streams.
type StreamChunk struct {
	Type       StreamChunkType
	Text       string
	ToolCallID string
	ToolName   string
	ArgsDelta  string
}

// StreamRequest describes a single model turn request.
type StreamRequest struct {
	Model        string
	SystemPrompt string
	Messages     []Message
	Tools        []ToolDefinition
	// ToolChoice: "" / "auto" | "required" | "none" | specific tool name
	ToolChoice  string
	MaxTokens   int
	Temperature float64
	// Reasoning requests a thinking level ("low" | "high" | "max"; "" leaves the provider default,
	// "off" disables). Mapped onto vendor-specific OpenAI-compatible parameters; providers that
	// reject them are retried without (see the HTTP 400 minimal retry).
	Reasoning string
}

// applyOpenAICompatReasoning maps StreamRequest.Reasoning onto vendor extensions of the
// OpenAI chat API. Explicitly enabling thinking matters behind gateways that route by requested
// capability or that serve hybrid models with thinking off by default.
func applyOpenAICompatReasoning(body map[string]any, model, level string) {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
		return
	}
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "deepseek"):
		if level == "off" {
			body["thinking"] = map[string]any{"type": "disabled"}
			return
		}
		body["thinking"] = map[string]any{"type": "enabled"}
		body["reasoning_effort"] = level
	case strings.Contains(m, "qwen"):
		body["enable_thinking"] = level != "off"
	}
}

// FinishReasonLength is the normalized StreamResponse.FinishReason for output cut off by the token
// limit (OpenAI "length", Anthropic "max_tokens", Ollama done_reason "length").
const FinishReasonLength = "length"

// normalizeFinishReason maps the vendor truncation reasons onto FinishReasonLength.
func normalizeFinishReason(reason string) string {
	switch reason {
	case "length", "max_tokens", "max_output_tokens", "model_context_window_exceeded":
		return FinishReasonLength
	}
	return reason
}

// StreamResponse is the assembled assistant message and usage for one model turn.
type StreamResponse struct {
	Message Message
	Usage   Usage
	// FinishReason is the provider stop reason, normalized so truncation is FinishReasonLength.
	// Empty when the provider did not report one.
	FinishReason string
}

// ErrResponseTooLarge is returned when an upstream response exceeds ProviderConfig.MaxResponseBytes.
// Silently truncating the stream would hand the agent loop a partial message as if it were complete.
var ErrResponseTooLarge = errors.New("reactagent: upstream response exceeds MaxResponseBytes")

type cappedReader struct {
	r         io.Reader
	remaining int64
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.remaining <= 0 {
		var probe [1]byte
		n, err := c.r.Read(probe[:])
		if n > 0 {
			return 0, ErrResponseTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > c.remaining {
		p = p[:c.remaining]
	}
	n, err := c.r.Read(p)
	c.remaining -= int64(n)
	return n, err
}

func (cfg ProviderConfig) capBody(body io.Reader) io.Reader {
	return &cappedReader{r: body, remaining: cfg.MaxResponseBytes}
}

// ErrStreamIdle is returned when the upstream sent nothing for ProviderConfig.IdleTimeout and the
// request was aborted. The stalled response is discarded, so hosts should treat it as retryable.
var ErrStreamIdle = errors.New("reactagent: upstream stream idle timeout")

// idleGuard cancels a request whose upstream stays silent for ProviderConfig.IdleTimeout. Its timer
// only runs while the streamer is blocked on the network (connect, headers, body reads), so a slow
// onChunk consumer never counts as upstream silence. A nil guard (IdleTimeout disabled) is a no-op.
type idleGuard struct {
	d      time.Duration
	timer  *time.Timer
	cancel context.CancelFunc
	fired  atomic.Bool
}

// watchIdle derives the request context the guard cancels; release stops the timer and the context.
func (cfg ProviderConfig) watchIdle(ctx context.Context) (context.Context, *idleGuard, func()) {
	if cfg.IdleTimeout <= 0 {
		return ctx, nil, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	g := &idleGuard{d: cfg.IdleTimeout, cancel: cancel}
	return ctx, g, func() {
		g.disarm()
		cancel()
	}
}

func (g *idleGuard) fire() {
	g.fired.Store(true)
	g.cancel()
}

func (g *idleGuard) arm() {
	if g == nil {
		return
	}
	if g.timer == nil {
		g.timer = time.AfterFunc(g.d, g.fire)
		return
	}
	g.timer.Reset(g.d)
}

func (g *idleGuard) disarm() {
	if g != nil && g.timer != nil {
		g.timer.Stop()
	}
}

// check replaces the cancellation error of a request the guard aborted with ErrStreamIdle. The
// context error is deliberately dropped: hosts must not mistake an idle abort for their own cancel.
func (g *idleGuard) check(err error) error {
	if err != nil && g != nil && g.fired.Load() {
		return fmt.Errorf("%w: no data for %s", ErrStreamIdle, g.d)
	}
	return err
}

func (g *idleGuard) wrap(r io.Reader) io.Reader {
	if g == nil {
		return r
	}
	return idleReader{r: r, g: g}
}

type idleReader struct {
	r io.Reader
	g *idleGuard
}

func (r idleReader) Read(p []byte) (int, error) {
	r.g.arm()
	n, err := r.r.Read(p)
	r.g.disarm()
	return n, r.g.check(err)
}

// streamErrorPayload decodes in-band error objects that gateways emit mid-stream
// (OpenAI-compat `{"error":{...}}`, Anthropic `{"type":"error","error":{...}}`, Ollama `{"error":"..."}`).
func streamErrorMessage(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var asString string
	if json.Unmarshal(raw, &asString) == nil {
		return strings.TrimSpace(asString)
	}
	var obj struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if msg := strings.TrimSpace(obj.Message); msg != "" {
			return msg
		}
		if obj.Type != "" {
			return obj.Type
		}
		if obj.Code != nil {
			return fmt.Sprint(obj.Code)
		}
	}
	return strings.TrimSpace(string(raw))
}

// ModelStreamer abstracts streaming tool-capable LLM providers.
type ModelStreamer interface {
	StreamTurn(ctx context.Context, req StreamRequest, onChunk func(StreamChunk)) (*StreamResponse, error)
}

// UpstreamHTTPError represents a non-2xx HTTP status returned by an LLM endpoint.
type UpstreamHTTPError struct {
	StatusCode int
	Body       string
}

func (e *UpstreamHTTPError) Error() string {
	return fmt.Sprintf("reactagent: upstream HTTP %d: %s", e.StatusCode, e.Body)
}

// ProviderConfig configures built-in OpenAI-compat, OpenAI Responses, Anthropic, and Ollama streamers.
type ProviderConfig struct {
	// Protocol: "openai" | "openai_compat" | "deepseek" | "qwen" | "openai_responses" | "anthropic" | "ollama"
	Protocol         string
	BaseURL          string
	APIKey           string
	ExtraHeaders     map[string]string
	HTTPClient       *http.Client
	MaxResponseBytes int64
	// IdleTimeout aborts a request once the upstream sends nothing for this long while the streamer
	// waits on it (connect, response headers, next stream bytes); 0 disables it. The error matches
	// ErrStreamIdle. With IdleTimeout set, the default HTTPClient has no overall timeout, so long
	// healthy streams are never cut off.
	IdleTimeout time.Duration
	// PrepareContext optionally decorates the per-request context (e.g. SSRF trusted dial pinning).
	PrepareContext func(ctx context.Context, targetURL string) (context.Context, error)
	// MapHTTPError optionally translates non-2xx responses into host-specific errors (e.g. 402 quota).
	MapHTTPError func(statusCode int, body []byte) error
}

// NewProviderStreamer returns a zero-dependency streaming tool-calling adapter for Protocol.
func NewProviderStreamer(cfg ProviderConfig) ModelStreamer {
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{}
		if cfg.IdleTimeout <= 0 {
			client.Timeout = 120 * time.Second
		}
	}
	maxBytes := cfg.MaxResponseBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxUpstreamBytes
	}
	cfg.HTTPClient = client
	cfg.MaxResponseBytes = maxBytes

	switch strings.ToLower(strings.TrimSpace(cfg.Protocol)) {
	case "anthropic":
		return &anthropicStreamer{cfg: cfg}
	case "ollama":
		return &ollamaStreamer{cfg: cfg}
	case "openai_responses":
		return &responsesStreamer{cfg: cfg}
	default:
		return &openAICompatStreamer{cfg: cfg}
	}
}

func (cfg ProviderConfig) mapErr(status int, body []byte) error {
	if cfg.MapHTTPError != nil {
		if err := cfg.MapHTTPError(status, body); err != nil {
			return markContextOverflow(status, body, err)
		}
	}
	snippet := strings.TrimSpace(string(body))
	if len(snippet) > 512 {
		snippet = snippet[:512]
	}
	return markContextOverflow(status, body, &UpstreamHTTPError{StatusCode: status, Body: snippet})
}

func (cfg ProviderConfig) prepareCtx(ctx context.Context, rawURL string) (context.Context, error) {
	if cfg.PrepareContext == nil {
		return ctx, nil
	}
	return cfg.PrepareContext(ctx, rawURL)
}

// post sends body as JSON with the protocol headers followed by ExtraHeaders.
func (cfg ProviderConfig) post(ctx context.Context, idle *idleGuard, endpoint string, body any, headers map[string]string) (*http.Response, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}
	for k, v := range cfg.ExtraHeaders {
		httpReq.Header.Set(k, v)
	}
	idle.arm()
	resp, err := cfg.HTTPClient.Do(httpReq)
	idle.disarm()
	if err != nil {
		return nil, idle.check(err)
	}
	return resp, nil
}

// readErrorBody reads the head of a failed response for mapErr.
func readErrorBody(resp *http.Response, idle *idleGuard) []byte {
	body, _ := io.ReadAll(io.LimitReader(idle.wrap(resp.Body), 8192))
	return body
}

// statusError maps a non-2xx response, or returns nil for 2xx.
func (cfg ProviderConfig) statusError(resp *http.Response, idle *idleGuard) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return cfg.mapErr(resp.StatusCode, readErrorBody(resp, idle))
}

// streamBody is the response body as the parsers read it: idle-guarded and capped.
func (cfg ProviderConfig) streamBody(resp *http.Response, idle *idleGuard) io.Reader {
	return cfg.capBody(idle.wrap(resp.Body))
}

func bearerHeaders(apiKey string) map[string]string {
	h := map[string]string{"Accept": "text/event-stream"}
	if key := strings.TrimSpace(apiKey); key != "" {
		h["Authorization"] = "Bearer " + key
	}
	return h
}

func stripTrailingV1(raw string) string {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if len(base) >= 3 && strings.EqualFold(base[len(base)-3:], "/v1") {
		base = strings.TrimRight(base[:len(base)-3], "/")
	}
	return base
}

var callSeq atomic.Int64

// newCallID makes a process-unique id for tool calls the upstream left unnamed, so ids never repeat
// across turns of one transcript.
func newCallID(prefix string) string {
	return fmt.Sprintf("%s%d", prefix, callSeq.Add(1))
}

// ============================================================================
// Stream parsing shared by the streamers
// ============================================================================

// lineReader yields lines of any length; the response cap (ErrResponseTooLarge) bounds them, so a
// long line is never truncated or rejected by a fixed scanner buffer.
type lineReader struct {
	br   *bufio.Reader
	long []byte
}

func newLineReader(r io.Reader) *lineReader {
	return &lineReader{br: bufio.NewReaderSize(r, 64*1024)}
}

// next returns the next line without its LF/CRLF terminator, valid until the following call. A final
// line without terminator is returned before io.EOF.
func (lr *lineReader) next() ([]byte, error) {
	line, err := lr.br.ReadSlice('\n')
	if err == bufio.ErrBufferFull {
		lr.long = append(lr.long[:0], line...)
		for err == bufio.ErrBufferFull {
			line, err = lr.br.ReadSlice('\n')
			lr.long = append(lr.long, line...)
		}
		line = lr.long
	}
	if err != nil && (err != io.EOF || len(line) == 0) {
		return nil, err
	}
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	if n := len(line); n > 0 && line[n-1] == '\r' {
		line = line[:n-1]
	}
	return line, nil
}

// sseReader parses Server-Sent Events: "field: value" lines (the space after the colon is optional),
// ":" comment lines, multi-line data joined with "\n", dispatch on a blank line or at EOF.
type sseReader struct {
	lines        *lineReader
	data         []byte
	pending      []byte
	pendingEvent string
	hasPending   bool
}

// next returns the next event's name and data (valid until the following call), or io.EOF.
func (r *sseReader) next() (string, []byte, error) {
	r.data = r.data[:0]
	event, hasData := "", false
	if r.hasPending {
		r.data = append(r.data, r.pending...)
		event, hasData, r.hasPending = r.pendingEvent, true, false
	}
	for {
		line, err := r.lines.next()
		if err != nil {
			if err == io.EOF && hasData {
				return event, r.data, nil
			}
			return "", nil, err
		}
		if len(line) == 0 {
			if hasData {
				return event, r.data, nil
			}
			event = ""
			continue
		}
		if line[0] == ':' {
			continue
		}
		field, value := line, line[len(line):]
		if i := bytes.IndexByte(line, ':'); i >= 0 {
			field, value = line[:i], line[i+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
		}
		switch string(field) {
		case "data":
			if hasData {
				// Producers that omit the blank line between events glue complete payloads together.
				// A complete JSON value cannot continue on the next line, so it is its own event.
				if json.Valid(r.data) || string(bytes.TrimSpace(r.data)) == "[DONE]" {
					r.pending = append(r.pending[:0], value...)
					r.pendingEvent, r.hasPending = event, true
					return event, r.data, nil
				}
				r.data = append(r.data, '\n')
			}
			r.data = append(r.data, value...)
			hasData = true
		case "event":
			event = string(value)
		}
	}
}

// errStopStream ends readSSE early without error (terminal event seen).
var errStopStream = errors.New("reactagent: stream complete")

// errStreamCut reports a stream that ended without its terminal event: the connection died
// mid-answer and the partial message must not pass as complete. It matches io.ErrUnexpectedEOF.
var errStreamCut = fmt.Errorf("reactagent: upstream stream ended before the response completed: %w", io.ErrUnexpectedEOF)

// readSSE calls fn with every non-empty data payload until EOF, "[DONE]", or fn returns
// errStopStream; ended reports whether one of the latter two terminated the stream.
func readSSE(r io.Reader, fn func(event string, payload []byte) error) (ended bool, err error) {
	sse := sseReader{lines: newLineReader(r)}
	for {
		event, data, err := sse.next()
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		data = bytes.TrimSpace(data)
		if len(data) == 0 {
			continue
		}
		if string(data) == "[DONE]" {
			return true, nil
		}
		if err := fn(event, data); err != nil {
			if err == errStopStream {
				return true, nil
			}
			return false, err
		}
	}
}

// toolCallAcc accumulates one streamed tool call.
type toolCallAcc struct {
	id   string
	name string
	args strings.Builder
}

// toolCallAccs assembles streamed tool calls in the order they started.
type toolCallAccs struct {
	list    []*toolCallAcc
	byIndex map[int]*toolCallAcc
	last    *toolCallAcc
}

func (a *toolCallAccs) start(index int, id, name string) *toolCallAcc {
	acc := &toolCallAcc{id: id, name: name}
	if a.byIndex == nil {
		a.byIndex = make(map[int]*toolCallAcc)
	}
	a.byIndex[index] = acc
	a.list = append(a.list, acc)
	a.last = acc
	return acc
}

// openAISlot resolves the call a streamed tool_calls fragment belongs to. Fragments are keyed by
// index, but some gateways send every call at index 0 (a fragment with a new id and a name then
// starts a new call) or omit index (the id, else the latest call, identifies it).
func (a *toolCallAccs) openAISlot(index *int, id, name string) *toolCallAcc {
	if index != nil {
		acc := a.byIndex[*index]
		if acc == nil || (id != "" && acc.id != "" && id != acc.id && name != "") {
			return a.start(*index, id, "")
		}
		a.last = acc
		return acc
	}
	if id != "" {
		for _, acc := range a.list {
			if acc.id == id {
				a.last = acc
				return acc
			}
		}
	} else if a.last != nil {
		return a.last
	}
	return a.start(-1-len(a.list), id, "")
}

// calls returns the named calls; upstream calls without id get a fresh one with idPrefix.
func (a *toolCallAccs) calls(idPrefix string) []ToolCall {
	var out []ToolCall
	for _, acc := range a.list {
		name := strings.TrimSpace(acc.name)
		if name == "" {
			continue
		}
		id := strings.TrimSpace(acc.id)
		if id == "" {
			id = newCallID(idPrefix)
		}
		out = append(out, ToolCall{ID: id, Name: name, Arguments: NormalizeJSONArguments([]byte(acc.args.String()))})
	}
	return out
}

// providerState is the Message.ProviderState envelope; each protocol owns one key and ignores the rest.
type providerState struct {
	Anthropic *anthropicState `json:"anthropic,omitempty"`
	Responses *responsesState `json:"openai_responses,omitempty"`
}

type anthropicState struct {
	Thinking []anthropicThinkingBlock `json:"thinking"`
}

// anthropicThinkingBlock is a thinking or redacted_thinking content block, replayed verbatim.
type anthropicThinkingBlock struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
}

func (b anthropicThinkingBlock) wire() map[string]any {
	if b.Type == "redacted_thinking" {
		return map[string]any{"type": b.Type, "data": b.Data}
	}
	return map[string]any{"type": "thinking", "thinking": b.Thinking, "signature": b.Signature}
}

type responsesState struct {
	// Reasoning holds the response's reasoning output items as returned.
	Reasoning []json.RawMessage `json:"reasoning"`
}

func decodeProviderState(raw json.RawMessage) providerState {
	var st providerState
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	}
	return st
}

func anthropicThinkingOf(m Message) []anthropicThinkingBlock {
	if st := decodeProviderState(m.ProviderState).Anthropic; st != nil {
		return st.Thinking
	}
	return nil
}

// ============================================================================
// 1. OpenAI / Tokeny Gateway / DeepSeek / Qwen / OpenAI-Compatible Streamer
// ============================================================================

// thinkTagSplitter separates inline <think>...</think> blocks streamed inside content deltas
// (used by DeepSeek-R1, QwQ, Qwen3, vLLM, and OpenAI-compat proxies) into reasoning vs text chunks.
type thinkTagSplitter struct {
	inThink bool
	pending string
}

func (ts *thinkTagSplitter) push(delta string, onReasoning func(string), onText func(string)) {
	if delta == "" {
		return
	}
	s := ts.pending + delta
	ts.pending = ""
	for len(s) > 0 {
		if !ts.inThink {
			if idx := indexFoldASCII(s, "<think>"); idx >= 0 {
				if idx > 0 {
					onText(s[:idx])
				}
				s = s[idx+len("<think>"):]
				ts.inThink = true
				continue
			}
			// Keep trailing partial "<think" prefix across chunks
			keep := partialTagSuffixLen(s, "<think>")
			if keep > 0 {
				if len(s) > keep {
					onText(s[:len(s)-keep])
				}
				ts.pending = s[len(s)-keep:]
				return
			}
			onText(s)
			return
		}
		if idx := indexFoldASCII(s, "</think>"); idx >= 0 {
			if idx > 0 {
				onReasoning(s[:idx])
			}
			s = s[idx+len("</think>"):]
			ts.inThink = false
			continue
		}
		keep := partialTagSuffixLen(s, "</think>")
		if keep > 0 {
			if len(s) > keep {
				onReasoning(s[:len(s)-keep])
			}
			ts.pending = s[len(s)-keep:]
			return
		}
		onReasoning(s)
		return
	}
}

func (ts *thinkTagSplitter) flush(onReasoning func(string), onText func(string)) {
	if ts.pending == "" {
		return
	}
	rem := ts.pending
	ts.pending = ""
	if ts.inThink {
		onReasoning(rem)
	} else {
		onText(rem)
	}
}

// indexFoldASCII finds an ASCII tag case-insensitively. Indices refer to s itself; lowering s first
// (strings.ToLower) can change byte lengths for some non-ASCII runes and misalign the slice.
func indexFoldASCII(s, tag string) int {
	for i := 0; i+len(tag) <= len(s); i++ {
		if equalFoldASCII(s[i:i+len(tag)], tag) {
			return i
		}
	}
	return -1
}

func equalFoldASCII(a, b string) bool {
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func partialTagSuffixLen(text, tag string) int {
	maxCheck := len(tag) - 1
	if len(text) < maxCheck {
		maxCheck = len(text)
	}
	for n := maxCheck; n > 0; n-- {
		if equalFoldASCII(text[len(text)-n:], tag[:n]) {
			return n
		}
	}
	return 0
}

type openAICompatStreamer struct {
	cfg ProviderConfig
}

func (s *openAICompatStreamer) StreamTurn(ctx context.Context, req StreamRequest, onChunk func(StreamChunk)) (*StreamResponse, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(s.cfg.BaseURL), "/") + "/chat/completions"
	reqCtx, err := s.cfg.prepareCtx(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	reqCtx, idle, release := s.cfg.watchIdle(reqCtx)
	defer release()

	maxTok := req.MaxTokens
	if maxTok <= 0 {
		maxTok = 4096
	}
	wireTools := buildOpenAITools(req.Tools)
	headers := bearerHeaders(s.cfg.APIKey)

	buildBody := func(minimal bool) map[string]any {
		// The minimal retry also stops replaying reasoning_content: several OpenAI-compatible
		// servers (e.g. deepseek-reasoner) reject it in input messages with HTTP 400.
		body := map[string]any{
			"model":      req.Model,
			"messages":   buildOpenAIMessages(req.SystemPrompt, req.Messages, !minimal),
			"stream":     true,
			"max_tokens": maxTok,
		}
		if len(wireTools) > 0 {
			body["tools"] = wireTools
			tc := strings.TrimSpace(req.ToolChoice)
			if !minimal {
				switch tc {
				case "", "auto":
					body["tool_choice"] = "auto"
				case "required", "none":
					body["tool_choice"] = tc
				default:
					body["tool_choice"] = map[string]any{
						"type":     "function",
						"function": map[string]any{"name": tc},
					}
				}
			}
		}
		if !minimal {
			body["stream_options"] = map[string]any{"include_usage": true}
			if req.Temperature > 0 {
				body["temperature"] = req.Temperature
			}
			applyOpenAICompatReasoning(body, req.Model, req.Reasoning)
		}
		return body
	}

	resp, err := s.cfg.post(reqCtx, idle, endpoint, buildBody(false), headers)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusBadRequest {
		firstErrBody := readErrorBody(resp, idle)
		_ = resp.Body.Close()
		firstErr := s.cfg.mapErr(http.StatusBadRequest, firstErrBody)
		// Dropping optional parameters cannot make an oversized prompt fit.
		if errors.Is(firstErr, ErrContextOverflow) {
			return nil, firstErr
		}
		retryResp, retryErr := s.cfg.post(reqCtx, idle, endpoint, buildBody(true), headers)
		if retryErr != nil {
			return nil, firstErr
		}
		resp = retryResp
	}
	defer resp.Body.Close()
	if err := s.cfg.statusError(resp, idle); err != nil {
		return nil, err
	}

	body := s.cfg.streamBody(resp, idle)
	// Handle non-streaming plain JSON response gracefully
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		raw, err := io.ReadAll(body)
		if err != nil {
			return nil, err
		}
		return parseOpenAINonStreamResponse(raw, onChunk, s.cfg.mapErr)
	}

	var (
		textBuf   strings.Builder
		reasonBuf strings.Builder
		splitter  thinkTagSplitter
		tools     toolCallAccs
		usage     Usage
		finish    string
	)
	emitReasoning := func(s string) {
		if s == "" {
			return
		}
		reasonBuf.WriteString(s)
		if onChunk != nil {
			onChunk(StreamChunk{Type: ChunkReasoningDelta, Text: s})
		}
	}
	emitText := func(s string) {
		if s == "" {
			return
		}
		textBuf.WriteString(s)
		if onChunk != nil {
			onChunk(StreamChunk{Type: ChunkTextDelta, Text: s})
		}
	}

	ended, err := readSSE(body, func(event string, data []byte) error {
		var chunk struct {
			Error   json.RawMessage `json:"error"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
					ToolCalls        []struct {
						Index    *int   `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
				TotalTokens      int64 `json:"total_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(data, &chunk) != nil {
			return nil
		}
		if event == "error" || streamErrorMessage(chunk.Error) != "" {
			return s.cfg.mapErr(http.StatusBadGateway, data)
		}
		if len(chunk.Choices) > 0 {
			if fr := chunk.Choices[0].FinishReason; fr != "" {
				finish = normalizeFinishReason(fr)
			}
			d := chunk.Choices[0].Delta
			if d.ReasoningContent != "" {
				emitReasoning(d.ReasoningContent)
			} else if d.Reasoning != "" {
				emitReasoning(d.Reasoning)
			}
			if d.Content != "" {
				splitter.push(d.Content, emitReasoning, emitText)
			}
			for _, tc := range d.ToolCalls {
				acc := tools.openAISlot(tc.Index, tc.ID, tc.Function.Name)
				if acc.id == "" {
					acc.id = tc.ID
				}
				// Some gateways repeat the full name in every fragment instead of streaming it once.
				if tc.Function.Name != "" && tc.Function.Name != acc.name {
					acc.name += tc.Function.Name
				}
				acc.args.WriteString(tc.Function.Arguments)
				if onChunk != nil && (tc.Function.Name != "" || tc.Function.Arguments != "") {
					onChunk(StreamChunk{
						Type:       ChunkToolCallDelta,
						ToolCallID: acc.id,
						ToolName:   acc.name,
						ArgsDelta:  tc.Function.Arguments,
					})
				}
			}
		}
		// Usage arrives on a final chunk with empty choices; gateways that attach zero usage to every
		// chunk must not wipe it.
		if u := chunk.Usage; u != nil && (u.PromptTokens > 0 || u.CompletionTokens > 0) {
			usage = Usage{PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens, TotalTokens: u.TotalTokens}
			if usage.TotalTokens == 0 {
				usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !ended && finish == "" {
		return nil, errStreamCut
	}
	splitter.flush(emitReasoning, emitText)

	calls := tools.calls("call_")
	finalText := textBuf.String()
	if len(calls) == 0 && strings.Contains(finalText, "<tool_call>") {
		rem, extracted := ExtractTextToolCalls(finalText)
		if len(extracted) > 0 {
			finalText = rem
			calls = extracted
		}
	}

	return &StreamResponse{
		Message: Message{
			Role:             RoleAssistant,
			Content:          finalText,
			ReasoningContent: reasonBuf.String(),
			ToolCalls:        calls,
		},
		Usage:        usage,
		FinishReason: finish,
	}, nil
}

func parseOpenAINonStreamResponse(raw []byte, onChunk func(StreamChunk), mapErr func(int, []byte) error) (*StreamResponse, error) {
	var parsed struct {
		Error   json.RawMessage `json:"error"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			TotalTokens      int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	if streamErrorMessage(parsed.Error) != "" {
		return nil, mapErr(http.StatusBadGateway, raw)
	}
	msg := Message{Role: RoleAssistant}
	finish := ""
	if len(parsed.Choices) > 0 {
		finish = normalizeFinishReason(parsed.Choices[0].FinishReason)
		cm := parsed.Choices[0].Message
		var rBuf, tBuf strings.Builder
		if cm.ReasoningContent != "" {
			rBuf.WriteString(cm.ReasoningContent)
		} else if cm.Reasoning != "" {
			rBuf.WriteString(cm.Reasoning)
		}
		var sp thinkTagSplitter
		sp.push(cm.Content, func(r string) { rBuf.WriteString(r) }, func(t string) { tBuf.WriteString(t) })
		sp.flush(func(r string) { rBuf.WriteString(r) }, func(t string) { tBuf.WriteString(t) })
		msg.ReasoningContent = rBuf.String()
		msg.Content = tBuf.String()
		if onChunk != nil && msg.ReasoningContent != "" {
			onChunk(StreamChunk{Type: ChunkReasoningDelta, Text: msg.ReasoningContent})
		}
		if onChunk != nil && msg.Content != "" {
			onChunk(StreamChunk{Type: ChunkTextDelta, Text: msg.Content})
		}
		for i, tc := range cm.ToolCalls {
			if strings.TrimSpace(tc.Function.Name) == "" {
				continue
			}
			cid := strings.TrimSpace(tc.ID)
			if cid == "" {
				cid = fmt.Sprintf("call_%d", i)
			}
			msg.ToolCalls = append(msg.ToolCalls, ToolCall{
				ID:        cid,
				Name:      strings.TrimSpace(tc.Function.Name),
				Arguments: NormalizeJSONArguments([]byte(tc.Function.Arguments)),
			})
		}
		if len(msg.ToolCalls) == 0 && strings.Contains(msg.Content, "<tool_call>") {
			rem, extracted := ExtractTextToolCalls(msg.Content)
			if len(extracted) > 0 {
				msg.Content = rem
				msg.ToolCalls = extracted
			}
		}
	}
	tot := parsed.Usage.TotalTokens
	if tot == 0 {
		tot = parsed.Usage.PromptTokens + parsed.Usage.CompletionTokens
	}
	return &StreamResponse{
		Message: msg,
		Usage: Usage{
			PromptTokens:     parsed.Usage.PromptTokens,
			CompletionTokens: parsed.Usage.CompletionTokens,
			TotalTokens:      tot,
		},
		FinishReason: finish,
	}, nil
}

func buildOpenAIMessages(systemPrompt string, msgs []Message, replayReasoning bool) []map[string]any {
	out := make([]map[string]any, 0, len(msgs)+1)
	if sp := strings.TrimSpace(systemPrompt); sp != "" {
		out = append(out, map[string]any{
			"role":    "system",
			"content": sp,
		})
	}
	// Tool messages cannot carry images on this protocol, and nothing may sit between the tool
	// results of one assistant turn, so tool images follow the whole run of results as a user message.
	var toolImages []string
	flushToolImages := func() {
		if len(toolImages) > 0 {
			out = append(out, openAIUserMessage("Images returned by the tool calls above:", toolImages))
			toolImages = nil
		}
	}
	for _, m := range msgs {
		if m.Role != RoleTool {
			flushToolImages()
		}
		switch m.Role {
		case RoleSystem:
			if strings.TrimSpace(m.Content) != "" {
				out = append(out, map[string]any{"role": "system", "content": m.Content})
			}
		case RoleUser:
			out = append(out, openAIUserMessage(m.Content, m.ImageURLs))
		case RoleAssistant:
			item := map[string]any{
				"role":    "assistant",
				"content": m.Content,
			}
			if replayReasoning && m.ReasoningContent != "" {
				item["reasoning_content"] = m.ReasoningContent
			}
			if len(m.ToolCalls) > 0 {
				tcs := make([]map[string]any, 0, len(m.ToolCalls))
				for i, tc := range m.ToolCalls {
					cid := tc.ID
					if cid == "" {
						cid = fmt.Sprintf("call_%d", i)
					}
					tcs = append(tcs, map[string]any{
						"id":   cid,
						"type": "function",
						"function": map[string]any{
							"name":      tc.Name,
							"arguments": tc.ArgsString(),
						},
					})
				}
				item["tool_calls"] = tcs
			}
			out = append(out, item)
		case RoleTool:
			out = append(out, map[string]any{
				"role":         "tool",
				"tool_call_id": m.ToolCallID,
				"content":      m.Content,
			})
			toolImages = append(toolImages, m.ImageURLs...)
		}
	}
	flushToolImages()
	return out
}

func openAIUserMessage(text string, imageURLs []string) map[string]any {
	if len(imageURLs) == 0 {
		return map[string]any{"role": "user", "content": text}
	}
	parts := make([]map[string]any, 0, len(imageURLs)+1)
	if strings.TrimSpace(text) != "" {
		parts = append(parts, map[string]any{"type": "text", "text": text})
	}
	for _, imgURL := range imageURLs {
		if u := strings.TrimSpace(imgURL); u != "" {
			parts = append(parts, map[string]any{
				"type":      "image_url",
				"image_url": map[string]any{"url": u, "detail": "high"},
			})
		}
	}
	return map[string]any{"role": "user", "content": parts}
}

func buildOpenAITools(tools []ToolDefinition) []map[string]any {
	if len(tools) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		params := t.Parameters
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"parameters":  params,
			},
		})
	}
	return out
}

// ============================================================================
// 2. Anthropic Messages API Streamer (/v1/messages)
// ============================================================================

type anthropicStreamer struct {
	cfg ProviderConfig
}

var anthropicEphemeral = map[string]any{"type": "ephemeral"}

// anthropicThinkingBudget returns the extended-thinking budget for a Reasoning level, or 0 when
// thinking stays off (level unset or "off", or a model without extended thinking).
func anthropicThinkingBudget(model, level string) int {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" || level == "off" {
		return 0
	}
	m := strings.ToLower(model)
	supported := false
	for _, family := range []string{"claude-3-7", "claude-sonnet-4", "claude-opus-4", "claude-haiku-4", "claude-4"} {
		if strings.Contains(m, family) {
			supported = true
			break
		}
	}
	if !supported {
		return 0
	}
	switch level {
	case "low":
		return 2048
	case "max":
		return 16384
	}
	return 8192
}

// anthropicCanThink reports whether thinking may be enabled for msgs. With thinking on, Anthropic
// requires each assistant message of an open tool-use loop (after the last user message) to start
// with its signed thinking blocks; messages produced without them would be rejected.
func anthropicCanThink(msgs []Message) bool {
	for i := len(msgs) - 1; i >= 0 && msgs[i].Role != RoleUser; i-- {
		if msgs[i].Role == RoleAssistant && len(anthropicThinkingOf(msgs[i])) == 0 {
			return false
		}
	}
	return true
}

// buildAnthropicRequest maps req onto a streaming /v1/messages body. Thinking excludes temperature
// and forced tool use (tool_choice any/tool), which fall back to auto.
func buildAnthropicRequest(req StreamRequest) map[string]any {
	sys, msgs := buildAnthropicMessages(req.SystemPrompt, req.Messages)
	maxTok := req.MaxTokens
	if maxTok <= 0 {
		maxTok = 4096
	}
	body := map[string]any{
		"model":    req.Model,
		"stream":   true,
		"messages": msgs,
	}
	if len(sys) > 0 {
		body["system"] = sys
	}
	budget := anthropicThinkingBudget(req.Model, req.Reasoning)
	if budget > 0 && !anthropicCanThink(req.Messages) {
		budget = 0
	}
	if budget > 0 {
		body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
		maxTok = max(maxTok, budget+4096)
	} else if req.Temperature > 0 {
		body["temperature"] = req.Temperature
	}
	body["max_tokens"] = maxTok
	if len(req.Tools) > 0 {
		antTools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			schema := t.Parameters
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			antTools = append(antTools, map[string]any{
				"name":         t.Name,
				"description":  t.Description,
				"input_schema": schema,
			})
		}
		antTools[len(antTools)-1]["cache_control"] = anthropicEphemeral
		body["tools"] = antTools
		// "none" keeps the tools: a transcript with tool_use blocks needs them declared.
		switch tc := strings.TrimSpace(req.ToolChoice); {
		case tc == "" || tc == "auto" || budget > 0 && tc != "none":
			body["tool_choice"] = map[string]any{"type": "auto"}
		case tc == "none":
			body["tool_choice"] = map[string]any{"type": "none"}
		case tc == "required":
			body["tool_choice"] = map[string]any{"type": "any"}
		default:
			body["tool_choice"] = map[string]any{"type": "tool", "name": tc}
		}
	}
	return body
}

// anthropicUsage counts cached prompt tokens separately; they all belong to PromptTokens.
type anthropicUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

func (u anthropicUsage) prompt() int64 {
	return u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
}

func (s *anthropicStreamer) StreamTurn(ctx context.Context, req StreamRequest, onChunk func(StreamChunk)) (*StreamResponse, error) {
	endpoint := stripTrailingV1(s.cfg.BaseURL) + "/v1/messages"
	reqCtx, err := s.cfg.prepareCtx(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	reqCtx, idle, release := s.cfg.watchIdle(reqCtx)
	defer release()

	headers := map[string]string{"Accept": "text/event-stream", "anthropic-version": "2023-06-01"}
	if key := strings.TrimSpace(s.cfg.APIKey); key != "" {
		headers["x-api-key"] = key
	}
	resp, err := s.cfg.post(reqCtx, idle, endpoint, buildAnthropicRequest(req), headers)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := s.cfg.statusError(resp, idle); err != nil {
		return nil, err
	}

	var (
		textBuf   strings.Builder
		reasonBuf strings.Builder
		tools     toolCallAccs
		thinking  []*anthropicThinkingBlock
		byIndex   = make(map[int]*anthropicThinkingBlock)
		usage     Usage
		finish    string
	)
	emitReasoning := func(s string) {
		if s == "" {
			return
		}
		reasonBuf.WriteString(s)
		if onChunk != nil {
			onChunk(StreamChunk{Type: ChunkReasoningDelta, Text: s})
		}
	}
	emitText := func(s string) {
		if s == "" {
			return
		}
		textBuf.WriteString(s)
		if onChunk != nil {
			onChunk(StreamChunk{Type: ChunkTextDelta, Text: s})
		}
	}

	ended, err := readSSE(s.cfg.streamBody(resp, idle), func(_ string, data []byte) error {
		var ev struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type      string          `json:"type"`
				ID        string          `json:"id"`
				Name      string          `json:"name"`
				Input     json.RawMessage `json:"input"`
				Text      string          `json:"text"`
				Thinking  string          `json:"thinking"`
				Signature string          `json:"signature"`
				Data      string          `json:"data"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				Signature   string `json:"signature"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Message struct {
				Usage anthropicUsage `json:"usage"`
			} `json:"message"`
			Usage anthropicUsage `json:"usage"`
		}
		if json.Unmarshal(data, &ev) != nil {
			return nil
		}
		switch ev.Type {
		case "error":
			status := http.StatusBadGateway
			if bytes.Contains(data, []byte("overloaded_error")) {
				status = http.StatusServiceUnavailable
			}
			return s.cfg.mapErr(status, data)
		case "message_start":
			if p := ev.Message.Usage.prompt(); p > 0 {
				usage.PromptTokens = p
			}
			if ev.Message.Usage.OutputTokens > 0 {
				usage.CompletionTokens = ev.Message.Usage.OutputTokens
			}
		case "content_block_start":
			cb := ev.ContentBlock
			switch cb.Type {
			case "tool_use":
				acc := tools.start(ev.Index, cb.ID, cb.Name)
				if len(cb.Input) > 0 && string(cb.Input) != "{}" {
					acc.args.Write(cb.Input)
				}
				if onChunk != nil {
					onChunk(StreamChunk{Type: ChunkToolCallDelta, ToolCallID: acc.id, ToolName: acc.name})
				}
			case "thinking", "redacted_thinking":
				b := &anthropicThinkingBlock{Type: cb.Type, Thinking: cb.Thinking, Signature: cb.Signature, Data: cb.Data}
				thinking = append(thinking, b)
				byIndex[ev.Index] = b
				emitReasoning(cb.Thinking)
			case "text":
				emitText(cb.Text)
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				emitText(ev.Delta.Text)
			case "thinking_delta":
				if b := byIndex[ev.Index]; b != nil {
					b.Thinking += ev.Delta.Thinking
				}
				emitReasoning(ev.Delta.Thinking)
			case "signature_delta":
				if b := byIndex[ev.Index]; b != nil {
					b.Signature += ev.Delta.Signature
				}
			case "input_json_delta":
				if acc := tools.byIndex[ev.Index]; acc != nil && ev.Delta.PartialJSON != "" {
					acc.args.WriteString(ev.Delta.PartialJSON)
					if onChunk != nil {
						onChunk(StreamChunk{
							Type:       ChunkToolCallDelta,
							ToolCallID: acc.id,
							ToolName:   acc.name,
							ArgsDelta:  ev.Delta.PartialJSON,
						})
					}
				}
			}
		case "message_delta":
			// message_delta usage is cumulative; newer API versions repeat the input counts there.
			if p := ev.Usage.prompt(); p > 0 {
				usage.PromptTokens = p
			}
			if ev.Usage.OutputTokens > 0 {
				usage.CompletionTokens = ev.Usage.OutputTokens
			}
			if ev.Delta.StopReason != "" {
				finish = normalizeFinishReason(ev.Delta.StopReason)
			}
		case "message_stop":
			return errStopStream
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !ended && finish == "" {
		return nil, errStreamCut
	}
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens

	msg := Message{
		Role:             RoleAssistant,
		Content:          textBuf.String(),
		ReasoningContent: reasonBuf.String(),
		ToolCalls:        tools.calls("toolu_"),
	}
	// Only signed blocks can be replayed; a block cut off before its signature is dropped.
	var kept []anthropicThinkingBlock
	for _, b := range thinking {
		if (b.Type == "thinking" && b.Signature != "") || (b.Type == "redacted_thinking" && b.Data != "") {
			kept = append(kept, *b)
		}
	}
	if len(kept) > 0 {
		msg.ProviderState, _ = json.Marshal(providerState{Anthropic: &anthropicState{Thinking: kept}})
	}
	return &StreamResponse{Message: msg, Usage: usage, FinishReason: finish}, nil
}

func anthropicImageBlocks(imageURLs []string) []map[string]any {
	blocks := make([]map[string]any, 0, len(imageURLs))
	for _, imgURL := range imageURLs {
		if mediaType, b64, ok := parseDataURLImage(imgURL); ok {
			blocks = append(blocks, map[string]any{
				"type":   "image",
				"source": map[string]any{"type": "base64", "media_type": mediaType, "data": b64},
			})
		} else if u := strings.TrimSpace(imgURL); strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
			blocks = append(blocks, map[string]any{
				"type":   "image",
				"source": map[string]any{"type": "url", "url": u},
			})
		}
	}
	return blocks
}

// buildAnthropicMessages returns the system blocks (cached as a prompt prefix) and the messages.
// Assistant messages replay their thinking blocks (ProviderState) ahead of text and tool_use.
func buildAnthropicMessages(systemPrompt string, msgs []Message) ([]map[string]any, []map[string]any) {
	var sysParts []string
	if sp := strings.TrimSpace(systemPrompt); sp != "" {
		sysParts = append(sysParts, sp)
	}
	var out []map[string]any

	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		switch m.Role {
		case RoleSystem:
			if strings.TrimSpace(m.Content) != "" {
				sysParts = append(sysParts, m.Content)
			}
		case RoleUser:
			if len(m.ImageURLs) > 0 {
				blocks := anthropicImageBlocks(m.ImageURLs)
				if strings.TrimSpace(m.Content) != "" {
					blocks = append(blocks, map[string]any{
						"type": "text",
						"text": m.Content,
					})
				}
				out = append(out, map[string]any{
					"role":    "user",
					"content": blocks,
				})
			} else {
				out = append(out, map[string]any{
					"role":    "user",
					"content": m.Content,
				})
			}
		case RoleAssistant:
			var blocks []map[string]any
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, map[string]any{
					"type": "text",
					"text": m.Content,
				})
			}
			for idx, tc := range m.ToolCalls {
				var inputObj any = map[string]any{}
				if len(tc.Arguments) > 0 {
					_ = json.Unmarshal(NormalizeJSONArguments(tc.Arguments), &inputObj)
				}
				cid := tc.ID
				if cid == "" {
					cid = fmt.Sprintf("toolu_%d", idx)
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    cid,
					"name":  tc.Name,
					"input": inputObj,
				})
			}
			if len(blocks) > 0 {
				if thinking := anthropicThinkingOf(m); len(thinking) > 0 {
					withThinking := make([]map[string]any, 0, len(thinking)+len(blocks))
					for _, b := range thinking {
						withThinking = append(withThinking, b.wire())
					}
					blocks = append(withThinking, blocks...)
				}
				out = append(out, map[string]any{
					"role":    "assistant",
					"content": blocks,
				})
			}
		case RoleTool:
			// Group consecutive tool results into one user message with tool_result blocks
			var resultBlocks []map[string]any
			for ; i < len(msgs) && msgs[i].Role == RoleTool; i++ {
				tm := msgs[i]
				var content any = tm.Content
				if len(tm.ImageURLs) > 0 {
					content = append([]map[string]any{{"type": "text", "text": tm.Content}}, anthropicImageBlocks(tm.ImageURLs)...)
				}
				resultBlocks = append(resultBlocks, map[string]any{
					"type":        "tool_result",
					"tool_use_id": tm.ToolCallID,
					"content":     content,
					"is_error":    tm.IsError,
				})
			}
			i-- // outer loop will i++
			out = append(out, map[string]any{
				"role":    "user",
				"content": resultBlocks,
			})
		}
	}
	var system []map[string]any
	if len(sysParts) > 0 {
		system = []map[string]any{{"type": "text", "text": strings.Join(sysParts, "\n\n"), "cache_control": anthropicEphemeral}}
	}
	return system, out
}

// ============================================================================
// 3. OpenAI Responses API Streamer (/v1/responses)
// ============================================================================

type responsesStreamer struct {
	cfg ProviderConfig
}

// responsesEffort maps StreamRequest.Reasoning onto reasoning.effort ("" sends no reasoning config).
func responsesEffort(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "off":
		return ""
	case "low":
		return "low"
	case "high", "max":
		return "high"
	}
	return "medium"
}

// buildResponsesRequest maps req onto a streaming /v1/responses body. With reasoning on, the request
// is stateless (store false) and asks for encrypted reasoning so it can be replayed next turn. The
// minimal variant (HTTP 400 retry) drops reasoning summaries and temperature, which some
// organizations and reasoning models reject.
func buildResponsesRequest(req StreamRequest, minimal bool) map[string]any {
	maxTok := req.MaxTokens
	if maxTok <= 0 {
		maxTok = 4096
	}
	effort := responsesEffort(req.Reasoning)
	body := map[string]any{
		"model":             req.Model,
		"input":             buildResponsesInput(req.Messages, effort != ""),
		"stream":            true,
		"max_output_tokens": maxTok,
	}
	if sp := strings.TrimSpace(req.SystemPrompt); sp != "" {
		body["instructions"] = sp
	}
	if effort != "" {
		reasoning := map[string]any{"effort": effort}
		if !minimal {
			reasoning["summary"] = "auto"
		}
		body["reasoning"] = reasoning
		body["include"] = []string{"reasoning.encrypted_content"}
		body["store"] = false
	}
	if req.Temperature > 0 && !minimal {
		body["temperature"] = req.Temperature
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			params := t.Parameters
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			// strict defaults to true on this API and would reject ordinary JSON Schemas.
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        t.Name,
				"description": t.Description,
				"parameters":  params,
				"strict":      false,
			})
		}
		body["tools"] = tools
		switch tc := strings.TrimSpace(req.ToolChoice); tc {
		case "", "auto":
			body["tool_choice"] = "auto"
		case "required", "none":
			body["tool_choice"] = tc
		default:
			body["tool_choice"] = map[string]any{"type": "function", "name": tc}
		}
	}
	return body
}

// buildResponsesInput maps the transcript onto input items. Stateless requests can only replay
// reasoning items that carry encrypted_content.
func buildResponsesInput(msgs []Message, stateless bool) []any {
	out := make([]any, 0, len(msgs))
	// Tool images follow the run of function_call_output items as one user message.
	var toolImages []string
	flushToolImages := func() {
		if len(toolImages) > 0 {
			out = append(out, responsesUserMessage("Images returned by the tool calls above:", toolImages))
			toolImages = nil
		}
	}
	for _, m := range msgs {
		if m.Role != RoleTool {
			flushToolImages()
		}
		switch m.Role {
		case RoleSystem:
			if strings.TrimSpace(m.Content) != "" {
				out = append(out, map[string]any{"type": "message", "role": "system", "content": m.Content})
			}
		case RoleUser:
			out = append(out, responsesUserMessage(m.Content, m.ImageURLs))
		case RoleAssistant:
			hasText := strings.TrimSpace(m.Content) != ""
			// A reasoning item must be followed by the output it produced.
			if st := decodeProviderState(m.ProviderState).Responses; st != nil && (hasText || len(m.ToolCalls) > 0) {
				for _, item := range st.Reasoning {
					if stateless {
						var r struct {
							EncryptedContent string `json:"encrypted_content"`
						}
						if json.Unmarshal(item, &r) != nil || r.EncryptedContent == "" {
							continue
						}
					}
					out = append(out, item)
				}
			}
			if hasText {
				out = append(out, map[string]any{
					"type":    "message",
					"role":    "assistant",
					"content": []map[string]any{{"type": "output_text", "text": m.Content}},
				})
			}
			for i, tc := range m.ToolCalls {
				cid := tc.ID
				if cid == "" {
					cid = fmt.Sprintf("call_%d", i)
				}
				out = append(out, map[string]any{
					"type":      "function_call",
					"call_id":   cid,
					"name":      tc.Name,
					"arguments": tc.ArgsString(),
				})
			}
		case RoleTool:
			out = append(out, map[string]any{
				"type":    "function_call_output",
				"call_id": m.ToolCallID,
				"output":  m.Content,
			})
			toolImages = append(toolImages, m.ImageURLs...)
		}
	}
	flushToolImages()
	return out
}

func responsesUserMessage(text string, imageURLs []string) map[string]any {
	parts := make([]map[string]any, 0, len(imageURLs)+1)
	if strings.TrimSpace(text) != "" || len(imageURLs) == 0 {
		parts = append(parts, map[string]any{"type": "input_text", "text": text})
	}
	for _, imgURL := range imageURLs {
		if u := strings.TrimSpace(imgURL); u != "" {
			parts = append(parts, map[string]any{"type": "input_image", "image_url": u, "detail": "auto"})
		}
	}
	return map[string]any{"type": "message", "role": "user", "content": parts}
}

func (s *responsesStreamer) StreamTurn(ctx context.Context, req StreamRequest, onChunk func(StreamChunk)) (*StreamResponse, error) {
	endpoint := stripTrailingV1(s.cfg.BaseURL) + "/v1/responses"
	reqCtx, err := s.cfg.prepareCtx(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	reqCtx, idle, release := s.cfg.watchIdle(reqCtx)
	defer release()

	headers := bearerHeaders(s.cfg.APIKey)
	resp, err := s.cfg.post(reqCtx, idle, endpoint, buildResponsesRequest(req, false), headers)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusBadRequest {
		firstErr := s.cfg.mapErr(http.StatusBadRequest, readErrorBody(resp, idle))
		_ = resp.Body.Close()
		if errors.Is(firstErr, ErrContextOverflow) {
			return nil, firstErr
		}
		retryResp, retryErr := s.cfg.post(reqCtx, idle, endpoint, buildResponsesRequest(req, true), headers)
		if retryErr != nil {
			return nil, firstErr
		}
		resp = retryResp
	}
	defer resp.Body.Close()
	if err := s.cfg.statusError(resp, idle); err != nil {
		return nil, err
	}

	var (
		textBuf   strings.Builder
		reasonBuf strings.Builder
		tools     toolCallAccs
		reasoning []json.RawMessage
		usage     Usage
		finish    string
	)
	emitReasoning := func(s string) {
		if s == "" {
			return
		}
		reasonBuf.WriteString(s)
		if onChunk != nil {
			onChunk(StreamChunk{Type: ChunkReasoningDelta, Text: s})
		}
	}

	ended, err := readSSE(s.cfg.streamBody(resp, idle), func(event string, data []byte) error {
		var ev struct {
			Type         string          `json:"type"`
			Delta        string          `json:"delta"`
			OutputIndex  int             `json:"output_index"`
			SummaryIndex int             `json:"summary_index"`
			Arguments    string          `json:"arguments"`
			Item         json.RawMessage `json:"item"`
			Response     struct {
				Status            string `json:"status"`
				IncompleteDetails *struct {
					Reason string `json:"reason"`
				} `json:"incomplete_details"`
				Usage *struct {
					InputTokens  int64 `json:"input_tokens"`
					OutputTokens int64 `json:"output_tokens"`
					TotalTokens  int64 `json:"total_tokens"`
				} `json:"usage"`
			} `json:"response"`
		}
		if json.Unmarshal(data, &ev) != nil {
			return nil
		}
		if ev.Type == "" {
			ev.Type = event
		}
		switch ev.Type {
		case "response.output_text.delta":
			if ev.Delta != "" {
				textBuf.WriteString(ev.Delta)
				if onChunk != nil {
					onChunk(StreamChunk{Type: ChunkTextDelta, Text: ev.Delta})
				}
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			emitReasoning(ev.Delta)
		case "response.reasoning_summary_part.added":
			if ev.SummaryIndex > 0 && reasonBuf.Len() > 0 {
				emitReasoning("\n\n")
			}
		case "response.output_item.added", "response.output_item.done":
			var item struct {
				Type      string `json:"type"`
				CallID    string `json:"call_id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			}
			if json.Unmarshal(ev.Item, &item) != nil {
				return nil
			}
			done := ev.Type == "response.output_item.done"
			switch item.Type {
			case "function_call":
				acc := tools.byIndex[ev.OutputIndex]
				if acc == nil {
					acc = tools.start(ev.OutputIndex, item.CallID, item.Name)
					if onChunk != nil {
						onChunk(StreamChunk{Type: ChunkToolCallDelta, ToolCallID: acc.id, ToolName: acc.name})
					}
				}
				if acc.id == "" {
					acc.id = item.CallID
				}
				if acc.name == "" {
					acc.name = item.Name
				}
				// The finished item carries the authoritative arguments.
				if done && item.Arguments != "" {
					acc.args.Reset()
					acc.args.WriteString(item.Arguments)
				}
			case "reasoning":
				if done {
					reasoning = append(reasoning, ev.Item)
				}
			}
		case "response.function_call_arguments.delta":
			if acc := tools.byIndex[ev.OutputIndex]; acc != nil && ev.Delta != "" {
				acc.args.WriteString(ev.Delta)
				if onChunk != nil {
					onChunk(StreamChunk{Type: ChunkToolCallDelta, ToolCallID: acc.id, ToolName: acc.name, ArgsDelta: ev.Delta})
				}
			}
		case "response.function_call_arguments.done":
			if acc := tools.byIndex[ev.OutputIndex]; acc != nil && ev.Arguments != "" {
				acc.args.Reset()
				acc.args.WriteString(ev.Arguments)
			}
		case "response.completed", "response.incomplete":
			if u := ev.Response.Usage; u != nil {
				usage = Usage{PromptTokens: u.InputTokens, CompletionTokens: u.OutputTokens, TotalTokens: u.TotalTokens}
				if usage.TotalTokens == 0 {
					usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
				}
			}
			finish = "stop"
			if d := ev.Response.IncompleteDetails; d != nil && d.Reason != "" {
				finish = normalizeFinishReason(d.Reason)
			} else if ev.Response.Status != "" && ev.Response.Status != "completed" {
				finish = ev.Response.Status
			}
			return errStopStream
		case "response.failed", "error":
			return s.cfg.mapErr(http.StatusBadGateway, data)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !ended {
		return nil, errStreamCut
	}

	msg := Message{
		Role:             RoleAssistant,
		Content:          textBuf.String(),
		ReasoningContent: reasonBuf.String(),
		ToolCalls:        tools.calls("call_"),
	}
	if len(reasoning) > 0 {
		msg.ProviderState, _ = json.Marshal(providerState{Responses: &responsesState{Reasoning: reasoning}})
	}
	return &StreamResponse{Message: msg, Usage: usage, FinishReason: finish}, nil
}

// ============================================================================
// 4. Ollama Native /api/chat Streamer
// ============================================================================

// addOllamaImages attaches base64 images (Ollama accepts them on any message).
func addOllamaImages(item map[string]any, imageURLs []string) {
	images := make([]string, 0, len(imageURLs))
	for _, imgURL := range imageURLs {
		if _, b64, ok := parseDataURLImage(imgURL); ok {
			images = append(images, b64)
		}
	}
	if len(images) > 0 {
		item["images"] = images
	}
}

type ollamaStreamer struct {
	cfg ProviderConfig
}

func buildOllamaMessages(systemPrompt string, msgs []Message) []map[string]any {
	var wireMsgs []map[string]any
	if sp := strings.TrimSpace(systemPrompt); sp != "" {
		wireMsgs = append(wireMsgs, map[string]any{"role": "system", "content": sp})
	}
	for _, m := range msgs {
		switch m.Role {
		case RoleSystem, RoleUser:
			item := map[string]any{"role": string(m.Role), "content": m.Content}
			if m.Role == RoleUser {
				addOllamaImages(item, m.ImageURLs)
			}
			wireMsgs = append(wireMsgs, item)
		case RoleAssistant:
			item := map[string]any{"role": "assistant", "content": m.Content}
			if len(m.ToolCalls) > 0 {
				tcs := make([]map[string]any, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					var argObj any = map[string]any{}
					_ = json.Unmarshal(NormalizeJSONArguments(tc.Arguments), &argObj)
					tcs = append(tcs, map[string]any{
						"id": tc.ID,
						"function": map[string]any{
							"name":      tc.Name,
							"arguments": argObj,
						},
					})
				}
				item["tool_calls"] = tcs
			}
			wireMsgs = append(wireMsgs, item)
		case RoleTool:
			item := map[string]any{
				"role":         "tool",
				"tool_name":    m.ToolName,
				"tool_call_id": m.ToolCallID,
				"content":      m.Content,
			}
			addOllamaImages(item, m.ImageURLs)
			wireMsgs = append(wireMsgs, item)
		}
	}
	return wireMsgs
}

func (s *ollamaStreamer) StreamTurn(ctx context.Context, req StreamRequest, onChunk func(StreamChunk)) (*StreamResponse, error) {
	endpoint := stripTrailingV1(s.cfg.BaseURL) + "/api/chat"
	reqCtx, err := s.cfg.prepareCtx(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	reqCtx, idle, release := s.cfg.watchIdle(reqCtx)
	defer release()

	body := map[string]any{
		"model":    req.Model,
		"messages": buildOllamaMessages(req.SystemPrompt, req.Messages),
		"stream":   true,
	}
	// Ollama has no tool_choice; "none" is honored by not offering the tools at all.
	if wireTools := buildOpenAITools(req.Tools); len(wireTools) > 0 && strings.TrimSpace(req.ToolChoice) != "none" {
		body["tools"] = wireTools
	}
	if req.Temperature > 0 || req.MaxTokens > 0 {
		opts := map[string]any{}
		if req.Temperature > 0 {
			opts["temperature"] = req.Temperature
		}
		if req.MaxTokens > 0 {
			opts["num_predict"] = req.MaxTokens
		}
		body["options"] = opts
	}

	headers := map[string]string{}
	if key := strings.TrimSpace(s.cfg.APIKey); key != "" {
		headers["Authorization"] = "Bearer " + key
	}
	resp, err := s.cfg.post(reqCtx, idle, endpoint, body, headers)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := s.cfg.statusError(resp, idle); err != nil {
		return nil, err
	}

	var (
		textBuf   strings.Builder
		reasonBuf strings.Builder
		calls     []ToolCall
		usage     Usage
		finish    string
		done      bool
	)
	lines := newLineReader(s.cfg.streamBody(resp, idle))
	for !done {
		raw, err := lines.next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			continue
		}
		var item struct {
			Error   json.RawMessage `json:"error"`
			Message struct {
				Content   string `json:"content"`
				Thinking  string `json:"thinking"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string          `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			Done            bool   `json:"done"`
			PromptEvalCount int64  `json:"prompt_eval_count"`
			EvalCount       int64  `json:"eval_count"`
			DoneReason      string `json:"done_reason"`
		}
		if json.Unmarshal(line, &item) != nil {
			continue
		}
		if streamErrorMessage(item.Error) != "" {
			return nil, s.cfg.mapErr(http.StatusBadGateway, line)
		}
		done = item.Done
		if item.DoneReason != "" {
			finish = normalizeFinishReason(item.DoneReason)
		}
		if item.Message.Thinking != "" {
			reasonBuf.WriteString(item.Message.Thinking)
			if onChunk != nil {
				onChunk(StreamChunk{Type: ChunkReasoningDelta, Text: item.Message.Thinking})
			}
		}
		if item.Message.Content != "" {
			textBuf.WriteString(item.Message.Content)
			if onChunk != nil {
				onChunk(StreamChunk{Type: ChunkTextDelta, Text: item.Message.Content})
			}
		}
		for _, tc := range item.Message.ToolCalls {
			name := strings.TrimSpace(tc.Function.Name)
			if name == "" {
				continue
			}
			// Older Ollama versions send no ids; per-turn counters would repeat across turns.
			id := strings.TrimSpace(tc.ID)
			if id == "" {
				id = newCallID("ollama_call_")
			}
			call := ToolCall{ID: id, Name: name, Arguments: NormalizeJSONArguments(tc.Function.Arguments)}
			calls = append(calls, call)
			if onChunk != nil {
				onChunk(StreamChunk{Type: ChunkToolCallDelta, ToolCallID: call.ID, ToolName: call.Name, ArgsDelta: string(call.Arguments)})
			}
		}
		if item.PromptEvalCount > 0 {
			usage.PromptTokens = item.PromptEvalCount
		}
		if item.EvalCount > 0 {
			usage.CompletionTokens = item.EvalCount
		}
	}
	if !done {
		return nil, errStreamCut
	}
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens

	finalText := textBuf.String()
	if len(calls) == 0 && strings.Contains(finalText, "<tool_call>") {
		rem, extracted := ExtractTextToolCalls(finalText)
		if len(extracted) > 0 {
			finalText = rem
			calls = extracted
		}
	}

	return &StreamResponse{
		Message: Message{
			Role:             RoleAssistant,
			Content:          finalText,
			ReasoningContent: reasonBuf.String(),
			ToolCalls:        calls,
		},
		Usage:        usage,
		FinishReason: finish,
	}, nil
}

func parseDataURLImage(raw string) (mediaType, base64Data string, ok bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "data:") {
		return "", "", false
	}
	comma := strings.IndexByte(s, ',')
	if comma < 0 {
		return "", "", false
	}
	meta := s[len("data:"):comma]
	data := strings.TrimSpace(s[comma+1:])
	if data == "" || !strings.Contains(strings.ToLower(meta), ";base64") {
		return "", "", false
	}
	mt := strings.TrimSpace(strings.Split(meta, ";")[0])
	if !strings.HasPrefix(mt, "image/") {
		return "", "", false
	}
	return mt, data, true
}
