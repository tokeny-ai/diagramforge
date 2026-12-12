package ai

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/reactagent"
)

// canvas_view: the agent asks to see the canvas; the server cannot render it, so the run's client
// renders a screenshot on request (ai.screenshot_request) and posts it back, and the tool hands the
// image to the model.

// canvasViewTimeout bounds how long canvas_view waits for the client's screenshot.
var canvasViewTimeout = 30 * time.Second

// platformOwner identifies who started a run; only they may deliver its screenshots.
type platformOwner struct {
	TenantID, ActorID string
}

type screenshotReply struct {
	dataURL string
	errText string
}

type pendingScreenshot struct {
	owner platformOwner
	ch    chan screenshotReply
}

// screenshotBroker pairs screenshot requests of running agents with the client uploads answering them.
type screenshotBroker struct {
	mu      sync.Mutex
	pending map[string]*pendingScreenshot
}

func (b *screenshotBroker) open(owner platformOwner) (string, <-chan screenshotReply, func()) {
	id := platform.NewID("shot")
	p := &pendingScreenshot{owner: owner, ch: make(chan screenshotReply, 1)}
	b.mu.Lock()
	if b.pending == nil {
		b.pending = map[string]*pendingScreenshot{}
	}
	b.pending[id] = p
	b.mu.Unlock()
	return id, p.ch, func() {
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
	}
}

// DeliverCanvasScreenshot answers a pending canvas_view request of the caller's own run with the
// rendered canvas (dataURL) or the reason it could not be rendered (errText).
func (s *Service) DeliverCanvasScreenshot(ctx context.Context, requestID, dataURL, errText string) error {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return platform.ErrUnauthorized(ErrCodeMCPUnauthorized, "missing request context")
	}
	shot := sanitizeCanvasScreenshotDataURL(dataURL)
	if shot == "" && errText == "" {
		return platform.NewError(http.StatusBadRequest, "DFG_AI_SCREENSHOT_INVALID", "dataUrl must be a PNG, JPEG or WebP data URL of at most 2 MB", false, nil)
	}
	s.shots.mu.Lock()
	p := s.shots.pending[requestID]
	if p != nil && p.owner != (platformOwner{TenantID: rc.TenantID, ActorID: rc.ActorID}) {
		p = nil // someone else's run: indistinguishable from an unknown request
	}
	s.shots.mu.Unlock()
	if p == nil {
		return platform.NewError(http.StatusNotFound, "DFG_AI_SCREENSHOT_UNKNOWN", "no pending screenshot request with this id", false, nil)
	}
	select {
	case p.ch <- screenshotReply{dataURL: shot, errText: SanitizePlainText(errText, 200)}:
	default: // already answered
	}
	return nil
}

func (r *canvasAgentRun) canvasViewTool() reactagent.ToolSpec {
	return reactagent.ToolSpec{
		Name:          "canvas_view",
		Description:   "Look at the canvas exactly as the user sees it: returns a screenshot of the rendered diagram plus its measured layout quality.",
		Parameters:    objectSchema(nil),
		ExecutionMode: reactagent.ModeSequential,
		Execute: func(ctx context.Context, call reactagent.ToolCall, _ reactagent.ToolUpdateEmitter) (reactagent.ToolResult, error) {
			r.mu.Lock()
			empty := r.topology == nil
			q := r.quality
			r.mu.Unlock()
			if empty {
				return reactagent.ToolResult{Content: "the canvas is empty", IsError: true}, nil
			}
			id, reply, done := r.s.shots.open(r.owner)
			defer done()
			r.emit("ai.screenshot_request", map[string]any{"requestId": id, "toolCallId": call.ID})
			timer := time.NewTimer(canvasViewTimeout)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return reactagent.ToolResult{}, ctx.Err()
			case <-timer.C:
				return reactagent.ToolResult{Content: fmt.Sprintf("no screenshot arrived within %s; use canvas_check instead", canvasViewTimeout), IsError: true}, nil
			case rep := <-reply:
				if rep.dataURL == "" {
					return reactagent.ToolResult{Content: "the client could not render the canvas: " + rep.errText, IsError: true}, nil
				}
				out, err := r.outbound(ctx, map[string]any{
					"screenshot": "attached: the canvas as rendered for the user",
					"quality":    qualityFacts(q),
					"totals":     map[string]int{"nodes": q.NodeCount, "edges": q.EdgeCount, "groups": q.GroupCount},
				})
				if err != nil {
					return reactagent.ToolResult{}, err
				}
				return reactagent.ToolResult{Content: out, ImageURLs: []string{rep.dataURL}}, nil
			}
		},
	}
}
