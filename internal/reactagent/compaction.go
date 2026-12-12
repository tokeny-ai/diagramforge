package reactagent

import (
	"context"
	"fmt"
	"strings"
)

// Context compaction (after pi-coding-agent): when the transcript of a run nears the model's
// context window, the older part is replaced by a structured summary written by the model itself,
// and the newest messages stay verbatim. The same happens once, more aggressively, when the
// provider rejects a request as too long.

// CompactionConfig enables automatic context compaction for a run.
type CompactionConfig struct {
	// ContextWindow is the model's context window in tokens; 0 disables threshold compaction
	// (an overflow rejected by the provider is still compacted once).
	ContextWindow int
	// ReserveTokens is the headroom kept free for the next response. Default max(16384, MaxTokens),
	// at most a quarter of the window.
	ReserveTokens int
	// KeepRecentTokens is roughly how much of the newest context stays verbatim. Default 20000,
	// at most a quarter of the window.
	KeepRecentTokens int
	// KeepRecentImages keeps only the newest N images (screenshots are large); older ones are
	// replaced by a short note. 0 keeps all.
	KeepRecentImages int
}

const (
	defaultReserveTokens    = 16384
	defaultKeepRecentTokens = 20000
	// imageTokenEstimate is a conservative per-image cost (pi uses 4800 chars).
	imageTokenEstimate = 1200
	// summaryToolResultChars caps each tool result in the text handed to the summarizer.
	summaryToolResultChars = 2000
	summaryMaxTokens       = 8192
)

// estimateTokens is a deliberately conservative size estimate: UTF-8 bytes / 3 overestimates
// English slightly and keeps CJK text (3 bytes per char, ~1 token each) from being undercounted.
func estimateTokens(m Message) int {
	n := len(m.Content) + len(m.ReasoningContent)
	for _, tc := range m.ToolCalls {
		n += len(tc.Name) + len(tc.Arguments)
	}
	return n/3 + 4 + len(m.ImageURLs)*imageTokenEstimate
}

func estimateMessagesTokens(msgs []Message) int {
	total := 0
	for _, m := range msgs {
		total += estimateTokens(m)
	}
	return total
}

func (c CompactionConfig) reserve(maxTokens int) int {
	r := c.ReserveTokens
	if r <= 0 {
		r = max(defaultReserveTokens, maxTokens)
	}
	if c.ContextWindow > 0 {
		r = min(r, c.ContextWindow/4)
	}
	return r
}

func (c CompactionConfig) keepRecent() int {
	k := c.KeepRecentTokens
	if k <= 0 {
		k = defaultKeepRecentTokens
	}
	if c.ContextWindow > 0 {
		k = min(k, c.ContextWindow/4)
	}
	return k
}

// pruneOldImages drops all but the newest keep tool-result images (screenshots) in place, leaving
// a note where each was. Images the user sent are the subject of the work and always stay.
func pruneOldImages(msgs []Message, keep int) {
	if keep <= 0 {
		return
	}
	seen := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		n := len(msgs[i].ImageURLs)
		if n == 0 || msgs[i].Role == RoleUser {
			continue
		}
		if seen+n <= keep {
			seen += n
			continue
		}
		kept := max(keep-seen, 0)
		seen = keep
		dropped := n - kept
		// Keep the newest images of this message (the end of the slice).
		msgs[i].ImageURLs = append([]string(nil), msgs[i].ImageURLs[dropped:]...)
		if len(msgs[i].ImageURLs) == 0 {
			msgs[i].ImageURLs = nil
		}
		msgs[i].Content = strings.TrimSpace(msgs[i].Content + fmt.Sprintf("\n[%d earlier image(s) omitted to save context]", dropped))
	}
}

// findCutPoint returns the index of the first message kept verbatim: walking back from the newest
// message until about keepTokens are covered, then moving to a user or assistant message so tool
// results never lose their call (forward if possible, else back to the call of the newest batch).
// A result <= start means nothing can be summarized.
func findCutPoint(msgs []Message, start, keepTokens int) int {
	acc := 0
	for i := len(msgs) - 1; i > start; i-- {
		acc += estimateTokens(msgs[i])
		if acc < keepTokens {
			continue
		}
		for j := i; j < len(msgs); j++ {
			if msgs[j].Role != RoleTool {
				return j
			}
		}
		for j := i - 1; j > start; j-- {
			if msgs[j].Role != RoleTool {
				return j
			}
		}
		return start
	}
	return start
}

const summaryMetaKey = "compactionSummary"

const summarizationSystemPrompt = `You are a context summarization assistant. Your task is to read a conversation between a user and an AI assistant, then produce a structured summary following the exact format specified.

Do NOT continue the conversation. Do NOT respond to any questions in the conversation. ONLY output the structured summary.`

const summarizationPrompt = `The messages above are a conversation to summarize. Create a structured context checkpoint summary that another LLM will use to continue the work.

Use this EXACT format:

## Goal
[What is the user trying to accomplish?]

## Constraints & Preferences
- [Constraints, preferences or requirements the user stated, or "(none)"]

## Progress
### Done
- [x] [Completed steps and changes]

### In Progress
- [ ] [Current work]

## Key Decisions
- **[Decision]**: [Brief rationale]

## Next Steps
1. [Ordered list of what should happen next]

## Critical Context
- [Ids, names, values, errors or results needed to continue, or "(none)"]

Keep each section concise. Preserve exact identifiers, ids, names and error messages. Write in the language the user writes in.`

const updateSummarizationPrompt = `The messages above are NEW conversation messages. Update the existing summary in <previous-summary> with them: keep everything still relevant, move finished items to Done, add new decisions and context, and drop what is obsolete. Use the same format.`

// serializeForSummary renders messages as plain text so the summarizer does not continue them.
func serializeForSummary(msgs []Message) string {
	var b strings.Builder
	for _, m := range msgs {
		switch m.Role {
		case RoleUser:
			if t := strings.TrimSpace(m.Content); t != "" {
				fmt.Fprintf(&b, "[User]: %s\n\n", t)
			}
		case RoleAssistant:
			if t := strings.TrimSpace(m.Content); t != "" {
				fmt.Fprintf(&b, "[Assistant]: %s\n\n", t)
			}
			if len(m.ToolCalls) > 0 {
				calls := make([]string, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					calls = append(calls, fmt.Sprintf("%s(%s)", tc.Name, truncateMiddle(tc.ArgsString(), summaryToolResultChars)))
				}
				fmt.Fprintf(&b, "[Assistant tool calls]: %s\n\n", strings.Join(calls, "; "))
			}
		case RoleTool:
			status := ""
			if m.IsError {
				status = " (error)"
			}
			fmt.Fprintf(&b, "[Tool result %s%s]: %s\n\n", m.ToolName, status, truncateMiddle(m.Content, summaryToolResultChars))
		}
		if len(m.ImageURLs) > 0 {
			fmt.Fprintf(&b, "[%d image(s) attached]\n\n", len(m.ImageURLs))
		}
	}
	return b.String()
}

// truncateMiddle keeps the head and tail of s within maxBytes (UTF-8 safe).
func truncateMiddle(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	head := maxBytes * 2 / 3
	tail := maxBytes - head
	for head > 0 && !isRuneStart(s[head]) {
		head--
	}
	cut := len(s) - tail
	for cut < len(s) && !isRuneStart(s[cut]) {
		cut++
	}
	return s[:head] + fmt.Sprintf("\n[... %d bytes omitted ...]\n", cut-head) + s[cut:]
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// compact replaces messages[...cut] with one summary message. keepTokens sets how much stays
// verbatim. The returned usage is what the summary call consumed; changed is false when there was
// nothing old enough to summarize.
func (a *Agent) compact(ctx context.Context, turn int, msgs []Message, reason string, tokensBefore, keepTokens int, emit EventListener) (out []Message, usage Usage, changed bool, err error) {
	info := &CompactionInfo{Reason: reason, TokensBefore: tokensBefore}
	start := 0
	var previous string
	if len(msgs) > 0 && msgs[0].Meta[summaryMetaKey] == true { // already compacted once
		start = 1
		previous, _ = msgs[0].Meta["summary"].(string)
	}
	cut := findCutPoint(msgs, start, keepTokens)
	if cut <= start {
		return msgs, Usage{}, false, nil
	}
	emit(Event{Type: EventCompactionStart, Turn: turn, Compaction: info})

	older := msgs[start:cut]
	// The request that started the work stays verbatim: summaries paraphrase, the user's words matter.
	// So do the pictures the user sent.
	var request string
	var requestImages []string
	for i := len(older) - 1; i >= 0; i-- {
		if older[i].Role == RoleUser && strings.TrimSpace(older[i].Content) != "" {
			request = truncateMiddle(older[i].Content, 8000)
			requestImages = older[i].ImageURLs
			break
		}
	}
	if start == 1 {
		requestImages = append(requestImages, msgs[0].ImageURLs...)
	}

	conversation := serializeForSummary(older)
	if limit := max(a.cfg.Compaction.ContextWindow, tokensBefore)*3 - summaryMaxTokens*3 - 4000; limit > 0 {
		conversation = truncateMiddle(conversation, limit)
	}
	prompt := "<conversation>\n" + conversation + "</conversation>\n\n" + summarizationPrompt
	if previous != "" {
		prompt = "<conversation>\n" + conversation + "</conversation>\n\n<previous-summary>\n" + previous + "\n</previous-summary>\n\n" + updateSummarizationPrompt + "\n\n" + summarizationPrompt
	}
	resp, err := a.cfg.Streamer.StreamTurn(ctx, StreamRequest{
		Model:        a.cfg.Model,
		SystemPrompt: summarizationSystemPrompt,
		Messages:     []Message{{Role: RoleUser, Content: prompt}},
		MaxTokens:    summaryMaxTokens,
	}, nil)
	summary := ""
	if err == nil && resp != nil {
		usage = resp.Usage
		summary = strings.TrimSpace(resp.Message.Content)
	}
	if summary == "" {
		if ctx.Err() != nil {
			return msgs, usage, false, ctx.Err()
		}
		// The summary call failed: trim mechanically so the run can go on.
		info.Fallback = true
		summary = previous
		if summary == "" {
			summary = "(no summary available)"
		}
		summary += fmt.Sprintf("\n\n%d earlier messages were removed to fit the context window; re-read the current state with your tools if you need details.", len(older))
	}

	content := "<context_summary>\nEarlier messages of this conversation were compacted to fit the context window. Summary:\n\n" + summary + "\n</context_summary>"
	if request != "" {
		content += "\n\n<original_request>\n" + request + "\n</original_request>"
	}
	head := Message{Role: RoleUser, Content: content, ImageURLs: requestImages, Meta: map[string]any{summaryMetaKey: true, "summary": summary}}
	out = make([]Message, 0, len(msgs)-cut+2)
	out = append(out, head)
	if msgs[cut].Role == RoleUser {
		// Two user messages in a row are rejected by some providers: merge into the summary.
		head.Content += "\n\n" + msgs[cut].Content
		head.ImageURLs = append(head.ImageURLs, msgs[cut].ImageURLs...)
		out[0] = head
		cut++
	}
	out = append(out, msgs[cut:]...)

	info.Summarized = len(older)
	info.TokensAfter = estimateMessagesTokens(out)
	emit(Event{Type: EventCompactionEnd, Turn: turn, Compaction: info, Usage: &usage})
	return out, usage, true, nil
}

// truncateToolResults is the last resort for an overflow with nothing left to summarize: it
// shortens every tool result except the newest batch.
func truncateToolResults(msgs []Message) bool {
	last := len(msgs) - 1
	for last >= 0 && msgs[last].Role == RoleTool {
		last--
	}
	changed := false
	for i := range max(last, 0) {
		if msgs[i].Role == RoleTool && len(msgs[i].Content) > summaryToolResultChars {
			msgs[i].Content = truncateMiddle(msgs[i].Content, summaryToolResultChars)
			changed = true
		}
	}
	return changed
}
