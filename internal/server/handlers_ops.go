package server

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/tokeny-ai/diagramforge/internal/ai"
	"github.com/tokeny-ai/diagramforge/internal/asset"
	"github.com/tokeny-ai/diagramforge/internal/auth"
	"github.com/tokeny-ai/diagramforge/internal/codec"
	"github.com/tokeny-ai/diagramforge/internal/collab"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/layout"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

// =============================================================================
// 1. Operational Probes & Prometheus Metrics
// =============================================================================

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeOK(w, r, http.StatusOK, map[string]any{
		"status": "alive",
	})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	st := s.lifecycle.Load()
	if st != StateReady {
		writeErr(w, r, platform.NewError(http.StatusServiceUnavailable, "DFG_OPS_NOT_READY",
			"server is not ready", true, map[string]any{"reason": lifecycleStateReason(st)}))
		return
	}
	if err := s.db.Ping(r.Context()); err != nil {
		writeErr(w, r, platform.NewError(http.StatusServiceUnavailable, "DFG_OPS_NOT_READY",
			"database unreachable", true, map[string]any{"reason": "db_unreachable"}))
		return
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	writeOK(w, r, http.StatusOK, map[string]any{
		"status":      "ready",
		"readyMs":     s.readyMs.Load(),
		"driver":      string(s.db.Driver()),
		"saasMode":    s.cfg.SaaSMode,
		"demoMode":    s.cfg.DemoMode,
		"heapAllocKB": ms.HeapAlloc / 1024,
		"sysKB":       ms.Sys / 1024,
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.checkMetricsAuth(r) {
		writeErr(w, r, platform.ErrForbidden("DFG_OPS_METRICS_FORBIDDEN", "metrics access denied",
			map[string]any{"reason": "metrics_access_denied"}))
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(s.metrics.RenderPrometheus())
}

// =============================================================================
// 2. Layout Engine Endpoints
// =============================================================================

func applyLayoutPatchToScene(doc *graph.SceneDocument, patch layout.LayoutPatch) {
	if doc == nil {
		return
	}
	for _, n := range patch.Nodes {
		if el, ok := doc.Elements[n.ID]; ok {
			el.X = n.X
			el.Y = n.Y
		}
	}
	for _, c := range patch.Containers {
		if el, ok := doc.Elements[c.ID]; ok {
			el.X = c.X
			el.Y = c.Y
			el.Width = c.Width
			el.Height = c.Height
		}
	}
	for _, e := range patch.Edges {
		if el, ok := doc.Elements[e.EdgeID]; ok {
			if el.Props == nil {
				el.Props = map[string]any{}
			}
			el.Props["sourcePoint"] = e.SourcePoint
			el.Props["targetPoint"] = e.TargetPoint
			el.Props["waypoints"] = e.Waypoints
			el.Props["sourcePort"] = e.SourcePort
			el.Props["targetPort"] = e.TargetPort
			el.Props["routeMode"] = e.RouteMode
		}
	}
}

func layoutPatchToMutations(doc *graph.SceneDocument, patch layout.LayoutPatch) []collab.Mutation {
	var muts []collab.Mutation
	for _, n := range patch.Nodes {
		el := doc.Elements[n.ID]
		if el == nil {
			continue
		}
		muts = append(muts, collab.Mutation{
			Kind:        "set_fields",
			ElementID:   n.ID,
			ElementType: el.Type,
			Fields:      map[string]any{"x": n.X, "y": n.Y},
		})
	}
	for _, c := range patch.Containers {
		el := doc.Elements[c.ID]
		if el == nil {
			continue
		}
		muts = append(muts, collab.Mutation{
			Kind:        "set_fields",
			ElementID:   c.ID,
			ElementType: el.Type,
			Fields:      map[string]any{"x": c.X, "y": c.Y, "width": c.Width, "height": c.Height},
		})
	}
	for _, e := range patch.Edges {
		muts = append(muts, collab.Mutation{
			Kind:        "set_fields",
			ElementID:   e.EdgeID,
			ElementType: "edge",
			Fields: map[string]any{
				"props.sourcePoint": e.SourcePoint,
				"props.targetPoint": e.TargetPoint,
				"props.waypoints":   e.Waypoints,
				"props.sourcePort":  e.SourcePort,
				"props.targetPort":  e.TargetPort,
				"props.routeMode":   e.RouteMode,
			},
		})
	}
	return muts
}

func (s *Server) handleDocumentAutoLayout(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocWrite); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		Direction layout.Direction         `json:"direction"`
		Options   layout.AutoLayoutOptions `json:"options"`
		Apply     *bool                    `json:"apply"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	scene, err := s.roomMgr.GetLiveDocumentState(r.Context(), rc.TenantID, docID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	res, err := s.layoutEngine.AutoLayout(r.Context(), layout.AutoLayoutRequest{
		Graph:     layout.FromSceneDocument(scene),
		Direction: body.Direction,
		Options:   body.Options,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	shouldApply := body.Apply == nil || *body.Apply
	var committedSeq int64
	if shouldApply {
		muts := layoutPatchToMutations(scene, res.Patch)
		if len(muts) > 0 {
			cr, cerr := submitInternalOpsChunked(r.Context(), s.roomMgr, collab.InternalOpRequest{
				TenantID:      rc.TenantID,
				DocID:         docID,
				ActorID:       rc.ActorID,
				OpKind:        "layout_batch",
				TxID:          platform.NewID("tx"),
				TxOwnerUserID: rc.ActorID,
				Mutations:     muts,
			})
			if cerr != nil {
				writeErr(w, r, cerr)
				return
			}
			committedSeq = cr.CommittedSeq
		}
	}
	writeOK(w, r, http.StatusOK, map[string]any{
		"result":  res,
		"applied": shouldApply,
		"newSeq":  committedSeq,
	})
}

func (s *Server) handleLayoutRoutePreview(w http.ResponseWriter, r *http.Request) {
	var req layout.RouteEdgesRequest
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &req); err != nil {
		writeErr(w, r, err)
		return
	}
	res, err := s.layoutEngine.RouteEdges(r.Context(), req)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, res)
}

func (s *Server) handleLayoutTidySubtree(w http.ResponseWriter, r *http.Request) {
	var req layout.TidySubtreeRequest
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &req); err != nil {
		writeErr(w, r, err)
		return
	}
	res, err := s.layoutEngine.TidySubtree(r.Context(), req)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, res)
}

// =============================================================================
// 3. Multi-Format Import & Zero-Chrome Vector Export
// =============================================================================

func (s *Server) readImportPayload(w http.ResponseWriter, r *http.Request, maxBytes int64) (raw []byte, opts codec.ImportOptions, workspaceID string, createDoc bool, err error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		var body struct {
			Content     string              `json:"content"`
			Source      string              `json:"source"`
			DDL         string              `json:"ddl"`
			XML         string              `json:"xml"`
			Options     codec.ImportOptions `json:"options"`
			Dialect     string              `json:"dialect"`
			Title       string              `json:"title"`
			WorkspaceID string              `json:"workspaceId"`
			CreateDoc   bool                `json:"createDoc"`
		}
		if _, derr := decodeJSONBody(w, r, maxBytes, &body); derr != nil {
			return nil, opts, "", false, derr
		}
		text := body.Content
		if text == "" {
			text = body.Source
		}
		if text == "" {
			text = body.DDL
		}
		if text == "" {
			text = body.XML
		}
		opts = body.Options
		if opts.Dialect == "" {
			opts.Dialect = body.Dialect
		}
		if opts.Title == "" {
			opts.Title = body.Title
		}
		return []byte(text), opts, body.WorkspaceID, body.CreateDoc, nil
	}
	if strings.HasPrefix(ct, "multipart/form-data") {
		if perr := r.ParseMultipartForm(maxBytes); perr != nil {
			return nil, opts, "", false, perr
		}
		file, _, ferr := r.FormFile("file")
		if ferr != nil {
			return nil, opts, "", false, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "multipart 'file' is required", nil)
		}
		defer file.Close()
		b, rerr := io.ReadAll(io.LimitReader(file, maxBytes+1))
		if rerr != nil {
			return nil, opts, "", false, rerr
		}
		opts.Dialect = r.FormValue("dialect")
		opts.Title = r.FormValue("title")
		return b, opts, r.FormValue("workspaceId"), strings.EqualFold(r.FormValue("createDoc"), "true"), nil
	}
	b, rerr := io.ReadAll(r.Body)
	if rerr != nil {
		return nil, opts, "", false, rerr
	}
	q := r.URL.Query()
	opts.Dialect = q.Get("dialect")
	opts.Title = q.Get("title")
	return b, opts, q.Get("workspaceId"), strings.EqualFold(q.Get("createDoc"), "true"), nil
}

func (s *Server) maybePersistImportedDoc(w http.ResponseWriter, r *http.Request, res *codec.ImportResult, workspaceID string, createDoc bool) {
	if !createDoc || res == nil || res.Scene == nil {
		writeOK(w, r, http.StatusOK, res)
		return
	}
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	release, err := s.quota.CheckAndReserve(r.Context(), QuotaDocuments, 1)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer release(true)

	wsID, err := s.resolveDefaultWorkspace(r.Context(), rc, workspaceID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocWrite, ext.ResourceRef{
		Kind: "workspace", TenantID: rc.TenantID, WorkspaceID: wsID, ResourceID: wsID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}
	doc, err := s.assetRepo.CreateDocument(r.Context(), asset.CreateDocumentRequest{
		TenantID:    rc.TenantID,
		WorkspaceID: wsID,
		Title:       res.Scene.Title,
		RenderStyle: res.Scene.RenderStyle,
		ThemeMode:   res.Scene.Theme,
		ActorID:     rc.ActorID,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	muts := collab.SceneDocumentToMutations(res.Scene)
	if len(muts) > 0 {
		if _, serr := submitMutationsOrdered(r.Context(), s.roomMgr, nil, true, collab.InternalOpRequest{
			TenantID:      rc.TenantID,
			DocID:         doc.ID,
			ActorID:       rc.ActorID,
			OpKind:        "import",
			TxID:          platform.NewID("tx"),
			TxOwnerUserID: rc.ActorID,
			Mutations:     muts,
		}); serr != nil {
			writeErr(w, r, serr)
			return
		}
		if room, rerr := s.roomMgr.GetOrHydrateRoom(r.Context(), rc.TenantID, doc.ID); rerr == nil {
			if ferr := room.FlushSync(r.Context()); ferr != nil {
				writeErr(w, r, ferr)
				return
			}
		}
		if liveScene, gerr := s.roomMgr.GetLiveDocumentState(r.Context(), rc.TenantID, doc.ID); gerr == nil && liveScene != nil {
			elems, _, _, frames := asset.CountSceneStats(liveScene)
			thumb := asset.RenderPreviewSVG(liveScene)
			if upd, uerr := s.assetRepo.UpdateDocumentMeta(r.Context(), rc.TenantID, doc.ID, asset.UpdateDocumentMetaPatch{
				ElementCount: &elems,
				FrameCount:   &frames,
				ThumbnailSVG: &thumb,
				ActorID:      rc.ActorID,
			}); uerr == nil && upd != nil {
				doc = upd
			}
		}
	}
	res.Scene.DocID = doc.ID
	writeOK(w, r, http.StatusCreated, map[string]any{
		"docId":  doc.ID,
		"meta":   doc,
		"import": res,
	})
}

func (s *Server) handleImportDrawio(w http.ResponseWriter, r *http.Request) {
	raw, opts, wsID, createDoc, err := s.readImportPayload(w, r, MaxBodyImport)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	res, err := s.codecSvc.ImportDrawio(r.Context(), raw, opts)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	s.maybePersistImportedDoc(w, r, res, wsID, createDoc)
}

func (s *Server) handleImportMermaid(w http.ResponseWriter, r *http.Request) {
	raw, opts, wsID, createDoc, err := s.readImportPayload(w, r, MaxBodyImport)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	res, err := s.codecSvc.ImportMermaid(r.Context(), string(raw), opts)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	s.maybePersistImportedDoc(w, r, res, wsID, createDoc)
}

func (s *Server) handleImportSQLDDL(w http.ResponseWriter, r *http.Request) {
	raw, opts, wsID, createDoc, err := s.readImportPayload(w, r, MaxBodyImport)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	res, err := s.codecSvc.ImportSQLDDL(r.Context(), string(raw), opts)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	s.maybePersistImportedDoc(w, r, res, wsID, createDoc)
}

func (s *Server) handleImportDfgPNG(w http.ResponseWriter, r *http.Request) {
	raw, _, wsID, createDoc, err := s.readImportPayload(w, r, MaxBodyImport)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	res, err := s.codecSvc.ImportDfgPNG(r.Context(), raw)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	s.maybePersistImportedDoc(w, r, res, wsID, createDoc)
}

func (s *Server) handleExportPDF(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocRead)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	var body struct {
		PageMode          string   `json:"pageMode"`
		FrameIDs          []string `json:"frameIds"`
		PaperSize         string   `json:"paperSize"`
		Orientation       string   `json:"orientation"`
		MarginPt          float64  `json:"marginPt"`
		RenderStyle       string   `json:"renderStyle"`
		FontPolicy        string   `json:"fontPolicy"`
		IncludeBackground bool     `json:"includeBackground"`
		IncludeGrid       bool     `json:"includeGrid"`
		Watermark         *bool    `json:"watermark"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}

	wantDisableWM := body.Watermark != nil && !*body.Watermark
	wmSpec, err := s.quota.CheckWatermarkOverrideAllowed(r.Context(), wantDisableWM)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	releasePool, err := s.exportPool.Acquire(r.Context(), rc.TenantID, s.cfg.SaaSMode)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer releasePool()

	scene, err := s.roomMgr.GetLiveDocumentState(r.Context(), rc.TenantID, docID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if body.FontPolicy == "" {
		// Default gracefully to fallback_latin if host has no CJK TTF installed so export never breaks unexpectedly
		if !s.exportSvc.FontStatus(r.Context()).CJKReady {
			body.FontPolicy = "fallback_latin"
		}
	}

	var buf bytes.Buffer
	meta, err := s.exportSvc.ExportPDF(r.Context(), scene, codec.PdfExportOptions{
		PageMode:          body.PageMode,
		FrameIDs:          body.FrameIDs,
		PaperSize:         body.PaperSize,
		Orientation:       body.Orientation,
		MarginPt:          body.MarginPt,
		RenderStyle:       body.RenderStyle,
		FontPolicy:        body.FontPolicy,
		IncludeBackground: body.IncludeBackground,
		IncludeGrid:       body.IncludeGrid,
	}, wmSpec, &buf)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	s.metrics.ObserveExport("pdf", time.Since(start))
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.pdf"`, sanitizeDownloadName(doc.Title)))
	w.Header().Set("X-DFG-Export-Pages", strconv.Itoa(meta.Pages))
	w.Header().Set("X-DFG-Export-Duration-Ms", strconv.FormatInt(meta.DurationMs, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) handleExportCode(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocRead)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	// D08 §6.5: if enforced watermark is active, only workspace owner may export code
	if pol, perr := s.quota.GetPolicy(r.Context(), rc.TenantID); perr == nil && (pol.watermark.Enforced == 1 || pol.quota.AllowWatermarkOverride == 0) {
		role := s.authSvc.LookupEffectiveWorkspaceRole(r.Context(), rc.TenantID, doc.WorkspaceID, rc.ActorID)
		if role != "owner" {
			writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
				"code export is restricted to workspace owners under enforced watermark policy",
				map[string]any{"reason": "enforced_watermark_code_export_owner_only"}))
			return
		}
	}

	scene, err := s.roomMgr.GetLiveDocumentState(r.Context(), rc.TenantID, docID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	q := r.URL.Query()
	format := strings.TrimSpace(q.Get("format"))
	if format == "" {
		format = "mermaid"
	}
	res, err := s.codecSvc.ExportCode(r.Context(), scene, codec.CodeExportOptions{
		Format:  format,
		Dialect: strings.TrimSpace(q.Get("dialect")),
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, res)
}

func (s *Server) handleExportGlyphPaths(w http.ResponseWriter, r *http.Request) {
	var req codec.GlyphPathsRequest
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &req); err != nil {
		writeErr(w, r, err)
		return
	}
	res, err := s.exportSvc.ExtractGlyphPaths(r.Context(), req)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, res)
}

func (s *Server) handleExportFontsStatus(w http.ResponseWriter, r *http.Request) {
	writeOK(w, r, http.StatusOK, s.exportSvc.FontStatus(r.Context()))
}

func sanitizeDownloadName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "diagram"
	}
	return out
}

// =============================================================================
// 4. AI Copilot, Skills, BYOK Providers & MCP Human Approval Endpoints
// =============================================================================

func wantsSSE(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream") ||
		r.URL.Query().Get("stream") == "1" ||
		strings.EqualFold(r.URL.Query().Get("stream"), "true")
}

// sseHeartbeat is how often an idle AI stream sends a comment line, so proxies (nginx
// proxy_read_timeout) and browsers keep a long agent run open while the model thinks.
var sseHeartbeat = 15 * time.Second

// sseStream serializes SSE writes from the agent and the heartbeat.
type sseStream struct {
	mu   sync.Mutex
	w    http.ResponseWriter
	fl   http.Flusher
	done chan struct{}
}

func startSSE(w http.ResponseWriter) *sseStream {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	s := &sseStream{w: w, fl: fl, done: make(chan struct{})}
	go func() {
		t := time.NewTicker(sseHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-s.done:
				return
			case <-t.C:
				s.mu.Lock()
				_, _ = io.WriteString(s.w, ": ping\n\n")
				if s.fl != nil {
					s.fl.Flush()
				}
				s.mu.Unlock()
			}
		}
	}()
	return s
}

func (s *sseStream) event(ev string, payload any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeSSEEvent(s.w, s.fl, ev, payload)
}

func (s *sseStream) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeSSEError(s.w, s.fl, err)
}

// close stops the heartbeat; no write happens after it returns.
func (s *sseStream) close() {
	close(s.done)
	s.mu.Lock()
	defer s.mu.Unlock()
}

func writeSSEEvent(w http.ResponseWriter, flusher http.Flusher, event string, data any) {
	raw, _ := json.Marshal(data)
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, string(raw))
	if flusher != nil {
		flusher.Flush()
	}
}

func writeSSEError(w http.ResponseWriter, flusher http.Flusher, err error) {
	payload := map[string]any{"message": RedactLogString(err.Error())}
	var ae *platform.AppError
	if errors.As(err, &ae) {
		payload["code"] = ae.Code
		payload["status"] = ae.HTTPStatus
		if ae.Message != "" {
			payload["message"] = RedactLogString(ae.Message)
		}
		if len(ae.Details) > 0 {
			payload["details"] = ae.Details
		}
	}
	writeSSEEvent(w, flusher, "ai.error", payload)
}

func (s *Server) handleAIGenerate(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	releasePool, err := s.aiPool.Acquire(r.Context(), rc.TenantID, s.cfg.SaaSMode)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer releasePool()

	var req ai.GenerateRequest
	if _, err := decodeJSONBody(w, r, MaxBodyImport, &req); err != nil {
		writeErr(w, r, err)
		return
	}
	if req.CreateDoc {
		wsID, werr := s.resolveDefaultWorkspace(r.Context(), rc, req.WorkspaceID)
		if werr != nil {
			writeErr(w, r, werr)
			return
		}
		if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocWrite, ext.ResourceRef{
			Kind: "workspace", TenantID: rc.TenantID, WorkspaceID: wsID, ResourceID: wsID,
		}); err != nil {
			writeErr(w, r, err)
			return
		}
		releaseQuota, qerr := s.quota.CheckAndReserve(r.Context(), QuotaDocuments, 1)
		if qerr != nil {
			writeErr(w, r, qerr)
			return
		}
		defer releaseQuota(true)
		req.WorkspaceID = wsID
	} else if req.ProviderID != "" || strings.EqualFold(strings.TrimSpace(req.Mode), "llm") {
		if strings.TrimSpace(req.WorkspaceID) != "" {
			if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocWrite, ext.ResourceRef{
				Kind: "workspace", TenantID: rc.TenantID, WorkspaceID: strings.TrimSpace(req.WorkspaceID), ResourceID: strings.TrimSpace(req.WorkspaceID),
			}); err != nil {
				writeErr(w, r, err)
				return
			}
		} else if err := s.requireWorkspaceWriteOrAdmin(r.Context(), rc); err != nil {
			writeErr(w, r, err)
			return
		}
	}

	if wantsSSE(r) {
		sse := startSSE(w)
		defer sse.close()
		res, gerr := s.aiSvc.Generate(r.Context(), req, sse.event)
		if gerr != nil {
			s.metrics.IncAIError("offline_skill", "generate_failed")
			sse.fail(gerr)
			return
		}
		s.metrics.ObserveAI(res.Engine, time.Since(start))
		return
	}

	res, err := s.aiSvc.Generate(r.Context(), req, nil)
	if err != nil {
		s.metrics.IncAIError("offline_skill", "generate_failed")
		writeErr(w, r, err)
		return
	}
	s.metrics.ObserveAI(res.Engine, time.Since(start))
	writeOK(w, r, http.StatusOK, res)
}

func (s *Server) handleAIPatch(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rc, _ := platform.FromContext(r.Context())
	releasePool, err := s.aiPool.Acquire(r.Context(), rc.TenantID, s.cfg.SaaSMode)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer releasePool()

	var req ai.PatchRequest
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &req); err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, req.DocID, auth.ActionDocWrite); err != nil {
		writeErr(w, r, err)
		return
	}

	if wantsSSE(r) {
		sse := startSSE(w)
		defer sse.close()
		res, perr := s.aiSvc.Patch(r.Context(), req, sse.event)
		if perr != nil {
			s.metrics.IncAIError("offline_skill", "patch_failed")
			sse.fail(perr)
			return
		}
		s.metrics.ObserveAI(res.Engine, time.Since(start))
		return
	}

	res, err := s.aiSvc.Patch(r.Context(), req, nil)
	if err != nil {
		s.metrics.IncAIError("offline_skill", "patch_failed")
		writeErr(w, r, err)
		return
	}
	s.metrics.ObserveAI(res.Engine, time.Since(start))
	writeOK(w, r, http.StatusOK, res)
}

// POST /api/v1/ai/screenshots/{requestId}: the client answers a running agent's canvas_view request
// with the rendered canvas (or the reason it could not render it).
func (s *Server) handleAIScreenshot(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DataURL string `json:"dataUrl"`
		Error   string `json:"error"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyImport, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	if err := s.aiSvc.DeliverCanvasScreenshot(r.Context(), r.PathValue("requestId"), body.DataURL, body.Error); err != nil {
		writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAIAudit(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rc, _ := platform.FromContext(r.Context())
	var body struct {
		DocID           string `json:"docId"`
		IncludeQuickFix *bool  `json:"includeQuickFix"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, body.DocID, auth.ActionDocRead); err != nil {
		writeErr(w, r, err)
		return
	}
	includeQF := true
	if body.IncludeQuickFix != nil {
		includeQF = *body.IncludeQuickFix
	}
	report, err := s.aiSvc.AuditDocument(r.Context(), body.DocID, includeQF)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	s.metrics.ObserveAI("offline_skill", time.Since(start))
	writeOK(w, r, http.StatusOK, report)
}

func (s *Server) handleAIApply(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var req ai.ApplyRequest
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &req); err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, req.DocID, auth.ActionDocWrite); err != nil {
		writeErr(w, r, err)
		return
	}
	res, err := s.aiSvc.ApplyPatch(r.Context(), req)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, res)
}

func (s *Server) handleAISkills(w http.ResponseWriter, r *http.Request) {
	writeOK(w, r, http.StatusOK, map[string]any{
		"items": s.aiSvc.Skills().ListSkills(),
	})
}

func (s *Server) handleAIListProviders(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	list, err := s.aiSvc.ListProviders(r.Context())
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleAIQuota(w http.ResponseWriter, r *http.Request) {
	writeOK(w, r, http.StatusOK, map[string]any{
		"enabled":       false,
		"managedAiOnly": false,
		"defaultModel":  s.cfg.DefaultAIModel,
		"models":        []any{},
	})
}

func (s *Server) handleAISaveProvider(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireTenantAdmin(r.Context(), rc); err != nil {
		writeErr(w, r, err)
		return
	}
	var in ai.ProviderUpsertInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	sum, err := s.aiSvc.SaveProvider(r.Context(), in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusCreated, sum)
}

func (s *Server) handleAIUpdateProvider(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireTenantAdmin(r.Context(), rc); err != nil {
		writeErr(w, r, err)
		return
	}
	var in ai.ProviderUpsertInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	in.KeyID = r.PathValue("keyId")
	sum, err := s.aiSvc.SaveProvider(r.Context(), in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, sum)
}

func (s *Server) handleAIDeleteProvider(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireTenantAdmin(r.Context(), rc); err != nil {
		writeErr(w, r, err)
		return
	}
	if err := s.aiSvc.DeleteProvider(r.Context(), r.PathValue("keyId")); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleAITestProvider(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireTenantAdmin(r.Context(), rc); err != nil {
		writeErr(w, r, err)
		return
	}
	releasePool, err := s.aiPool.Acquire(r.Context(), rc.TenantID, s.cfg.SaaSMode)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer releasePool()
	if err := s.aiSvc.TestProvider(r.Context(), r.PathValue("keyId")); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"healthy": true})
}

func (s *Server) handleAIGetApproval(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	apr, err := s.aiSvc.GetPendingApproval(r.Context(), r.PathValue("approvalId"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, apr.DocID, auth.ActionDocWrite); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, apr)
}

func (s *Server) handleAIApprove(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	approvalID := r.PathValue("approvalId")
	apr, err := s.aiSvc.GetPendingApproval(r.Context(), approvalID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, apr.DocID, auth.ActionDocWrite)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	rc.WorkspaceRole = s.authSvc.LookupEffectiveDocumentRole(r.Context(), rc.TenantID, doc.WorkspaceID, doc.ID, rc.ActorID)
	ctx := platform.WithRequestContext(r.Context(), rc)
	res, err := s.aiSvc.ApprovePendingAction(ctx, approvalID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, res)
}

func (s *Server) handleAIRejectApproval(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	approvalID := r.PathValue("approvalId")
	apr, err := s.aiSvc.GetPendingApproval(r.Context(), approvalID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, apr.DocID, auth.ActionDocWrite)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	role := s.authSvc.LookupEffectiveDocumentRole(r.Context(), rc.TenantID, doc.WorkspaceID, doc.ID, rc.ActorID)
	if role != "owner" && role != "editor" {
		writeErr(w, r, platform.ErrForbidden(ai.ErrCodeMCPScopeDenied, "owner or editor role required to reject patch", map[string]any{"reason": "write_scope_required"}))
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	_, _ = decodeJSONBody(w, r, MaxBodyREST, &body)
	reason := strings.TrimSpace(body.Reason)
	if reason == "" {
		reason = "user_rejected"
	}
	consumed, ok := s.aiSvc.ApprovalStore().Consume(approvalID, rc.TenantID)
	if !ok {
		writeErr(w, r, ai.ErrApprovalNotFound())
		return
	}
	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID:     rc.TenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "ai.approval.rejected",
			RiskLevel:    "L2",
			ResourceKind: "document",
			ResourceID:   consumed.DocID,
			ClientIP:     rc.ClientIP,
			RequestID:    rc.RequestID,
			Payload: map[string]any{
				"approvalId":     consumed.ID,
				"docId":          consumed.DocID,
				"mcpActorId":     consumed.MCPActorID,
				"rejecterUserId": rc.ActorID,
				"reason":         reason,
			},
		})
	}
	writeOK(w, r, http.StatusOK, map[string]any{
		"approvalId": consumed.ID,
		"docId":      consumed.DocID,
		"approved":   false,
		"rejected":   true,
		"reason":     reason,
	})
}

// =============================================================================
// 5. Runtime Policy, Branding, Watermark & Tenant Policy
// =============================================================================

func (s *Server) handleRuntimePolicy(w http.ResponseWriter, r *http.Request) {
	tenantID := storage.TenantDefaultID
	if rc, ok := platform.FromContext(r.Context()); ok && rc.TenantID != "" {
		tenantID = rc.TenantID
	}
	pol, err := s.quota.GetPolicy(r.Context(), tenantID)
	if err != nil {
		pol.quota = CEQuotaPolicy()
		pol.watermark = DefaultWatermarkPolicy()
	}
	branding, _ := s.branding.ResolveBranding(r.Context(), tenantID)
	remoteIP := extractRemoteIP(r.RemoteAddr)
	autoLoginActive := s.cfg.AutoLoginUnsafe && !s.cfg.SaaSMode && isLoopbackIPString(remoteIP) && isLoopbackHostHeader(r.Host) && !hasAnyProxyHeader(r)

	writeOK(w, r, http.StatusOK, map[string]any{
		"saasMode":           s.cfg.SaaSMode,
		"demoMode":           s.cfg.DemoMode,
		"autoLogin":          autoLoginActive,
		"ssoEnabled":         false,
		"providerName":       "",
		"managedAiOnly":      false,
		"defaultAiModel":     s.cfg.DefaultAIModel,
		"rechargeUrl":        "",
		"defaultWorkspaceId": s.defaultWorkspaceID,
		"quota":              pol.quota,
		"branding":           branding,
		"watermark": map[string]any{
			"enabled":          pol.watermark.Enabled == 1 && !s.watermark.IsNoop(),
			"enforced":         pol.watermark.Enforced == 1,
			"allowDfgPngEmbed": pol.watermark.Enforced == 0,
			"renderer":         s.watermark.Name(),
		},
	})
}

func (s *Server) handleRuntimeBranding(w http.ResponseWriter, r *http.Request) {
	tenantID := storage.TenantDefaultID
	branding, err := s.branding.ResolveBranding(r.Context(), tenantID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	raw, _ := json.Marshal(branding)
	etag := `"` + auth.SHA256Hex(raw)[:16] + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", etag)
	writeOK(w, r, http.StatusOK, branding)
}

func (s *Server) handleRuntimeWatermark(w http.ResponseWriter, r *http.Request) {
	spec, err := s.quota.CheckWatermarkOverrideAllowed(r.Context(), false)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	renderTarget := "dom_overlay"
	if spec.Enforced {
		renderTarget = "canvas_frame"
	}
	writeOK(w, r, http.StatusOK, map[string]any{
		"spec":             spec,
		"renderTarget":     renderTarget,
		"allowDfgPngEmbed": !spec.Enforced,
	})
}

func (s *Server) handleWatermarkTamper(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var body map[string]any
	_, _ = decodeJSONBody(w, r, MaxBodyREST, &body)
	s.metrics.IncWatermarkTamper()
	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID:     rc.TenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "ops.watermark.tamper_detected",
			RiskLevel:    "L2",
			ResourceKind: "tenant",
			ResourceID:   rc.TenantID,
			ClientIP:     rc.ClientIP,
			RequestID:    rc.RequestID,
			Payload:      body,
		})
	}
	writeOK(w, r, http.StatusOK, map[string]any{"recorded": true})
}

func (s *Server) handleGetCurrentQuota(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	pol, err := s.quota.GetPolicy(r.Context(), rc.TenantID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	usage, _ := storage.CountTenantUsage(r.Context(), s.db, rc.TenantID)
	writeOK(w, r, http.StatusOK, map[string]any{
		"saasMode": s.cfg.SaaSMode,
		"plan":     pol.record.Plan,
		"status":   pol.record.Status,
		"quota":    pol.quota,
		"usage":    usage,
	})
}

func (s *Server) handleUpdateCurrentQuota(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.SaaSMode {
		writeErr(w, r, platform.ErrForbidden("DFG_QUOTA_CE_IMMUTABLE", "quota policy is immutable in CE mode",
			map[string]any{"reason": "ce_mode_quota_readonly"}))
		return
	}
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireTenantAdmin(r.Context(), rc); err != nil {
		writeErr(w, r, err)
		return
	}
	var qp QuotaPolicy
	rawBody, err := decodeJSONBody(w, r, MaxBodyREST, &qp)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	confirmTok := strings.TrimSpace(r.Header.Get("X-DFG-Confirm-Token"))
	if err := s.authSvc.VerifyAndConsumeConfirmToken(r.Context(), rc, confirmTok,
		"PATCH", "/api/v1/tenants/{tenantId}/quota", r.URL.RawQuery, rc.TenantID, rawBody); err != nil {
		writeErr(w, r, err)
		return
	}
	if qp.SchemaVersion < 1 {
		qp.SchemaVersion = 1
	}
	qBytes, _ := json.Marshal(qp)
	qStr := string(qBytes)
	upd, err := storage.UpdateTenantPolicy(r.Context(), s.db, rc.TenantID, &qStr, nil, nil, nil)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	s.quota.InvalidateTenant(rc.TenantID)
	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID: rc.TenantID, ActorID: rc.ActorID, ActorKind: rc.ActorKind,
			EventType: "ops.quota.updated", RiskLevel: "L3",
			ResourceKind: "tenant", ResourceID: rc.TenantID,
			ClientIP: rc.ClientIP, RequestID: rc.RequestID,
			Payload: map[string]any{"plan": upd.Plan},
		})
	}
	writeOK(w, r, http.StatusOK, qp)
}

func (s *Server) handleUpdateCurrentBranding(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireTenantAdmin(r.Context(), rc); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		ProductName         string   `json:"productName"`
		LogoSVG             string   `json:"logoSvg"`
		FaviconDataURI      string   `json:"faviconDataUri"`
		AccentColor         string   `json:"accentColor"`
		FooterText          string   `json:"footerText"`
		AllowedEmbedOrigins []string `json:"allowedEmbedOrigins"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	cleanLogo, cleanFav, err := SanitizeBrandingPayload(body.LogoSVG, body.FaviconDataURI, body.AccentColor, body.AllowedEmbedOrigins)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	body.LogoSVG = cleanLogo
	body.FaviconDataURI = cleanFav
	bBytes, _ := json.Marshal(body)
	bStr := string(bBytes)
	if _, err := storage.UpdateTenantPolicy(r.Context(), s.db, rc.TenantID, nil, nil, &bStr, nil); err != nil {
		writeErr(w, r, err)
		return
	}
	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID: rc.TenantID, ActorID: rc.ActorID, ActorKind: rc.ActorKind,
			EventType: "ops.branding.updated", RiskLevel: "L2",
			ResourceKind: "tenant", ResourceID: rc.TenantID,
			ClientIP: rc.ClientIP, RequestID: rc.RequestID,
			Payload: map[string]any{"productName": body.ProductName},
		})
	}
	writeOK(w, r, http.StatusOK, body)
}

// =============================================================================
// 6. Collab WebSocket Ticket & Upgrade + Embed + SPA Static Serving
// =============================================================================

func (s *Server) handleCreateWSTicket(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocRead)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	// Resolve caller's workspace role onto rc so RoomManager enforces readonly accurately
	if rc.ActorKind != "guest" && rc.WorkspaceRole == "" {
		rc.WorkspaceRole = s.authSvc.LookupEffectiveDocumentRole(r.Context(), rc.TenantID, doc.WorkspaceID, doc.ID, rc.ActorID)
	}
	displayName := s.authSvc.ResolveActorDisplayName(r.Context(), rc)
	ticket, expMs := s.wsTickets.Issue(rc, docID, displayName)
	writeOK(w, r, http.StatusOK, map[string]any{
		"ticket":    ticket,
		"docId":     docID,
		"expiresAt": expMs,
		"wsPath":    "/ws/v1/rooms/" + docID + "?ticket=" + ticket,
	})
}

func (s *Server) handleCollabWS(w http.ResponseWriter, r *http.Request) {
	if s.lifecycle.Load() >= StateDraining {
		writeErr(w, r, platform.NewError(http.StatusServiceUnavailable, "DFG_OPS_SERVER_DRAINING",
			"server is draining", true, map[string]any{"reason": "shutdown_in_progress"}))
		return
	}
	docID := r.PathValue("docId")
	reqID := requestIDOf(r)
	clientIP := resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)

	// Capture & immediately strip untrusted X-DFG-Tenant-ID header (same Layer 1 IDOR check as requireAuth).
	claimedTenant := strings.TrimSpace(r.Header.Get("X-DFG-Tenant-ID"))
	r.Header.Del("X-DFG-Tenant-ID")

	// Origin check for WS (scheme + host; never mix tenant allowedEmbedOrigins here per D08 X-14)
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if !s.originMatchesRequestHost(origin, r) && !s.isAllowedGlobalOrigin(origin) {
			writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "cross-origin WebSocket rejected",
				map[string]any{"reason": "ws_origin_denied"}))
			return
		}
	}

	var rc platform.RequestContext
	var displayName string

	if ticket := strings.TrimSpace(r.URL.Query().Get("ticket")); ticket != "" {
		ent, ok := s.wsTickets.Consume(ticket, docID)
		if !ok {
			writeErr(w, r, platform.ErrUnauthorized("DFG_AUTH_UNAUTHORIZED", "invalid or expired ws ticket"))
			return
		}
		rc = ent.rc
		displayName = ent.displayName
		if s.checkTenantHeaderForgery(w, r, rc, claimedTenant, clientIP, reqID) {
			return
		}
	} else {
		authIn, _ := extractAuthInputFromHTTP(r, clientIP)
		authed, err := s.authenticator.Authenticate(r.Context(), authIn)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		if !s.cfg.SaaSMode {
			authed.TenantID = storage.TenantDefaultID
		}
		if s.checkTenantHeaderForgery(w, r, authed, claimedTenant, clientIP, reqID) {
			return
		}
		doc, err := s.loadAuthorizedDocument(r.Context(), authed, docID, auth.ActionDocRead)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		if authed.ActorKind != "guest" && authed.WorkspaceRole == "" {
			authed.WorkspaceRole = s.authSvc.LookupEffectiveDocumentRole(r.Context(), authed.TenantID, doc.WorkspaceID, doc.ID, authed.ActorID)
		}
		rc = authed
		displayName = s.authSvc.ResolveActorDisplayName(r.Context(), rc)
	}

	s.metrics.IncWSConnections(1)
	defer s.metrics.IncWSConnections(-1)
	s.roomMgr.ServeWS(w, r, rc, docID, displayName)
}

func (s *Server) isAllowedGlobalOrigin(origin string) bool {
	for _, o := range s.cfg.AllowedOrigins {
		if strings.EqualFold(strings.TrimSpace(o), strings.TrimSpace(origin)) {
			return true
		}
	}
	return false
}

func (s *Server) handleEmbedPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	frameAncestors := "'self'"
	tenantID := ""
	if !s.cfg.SaaSMode {
		tenantID = storage.TenantDefaultID
	} else {
		// In SaaS mode, never fall back to tnt_default's AllowedEmbedOrigins; only use a verified tenant.
		r.Header.Del("X-DFG-Tenant-ID")
		clientIP := resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)
		authIn, _ := extractAuthInputFromHTTP(r, clientIP)
		if tok := strings.TrimSpace(r.PathValue("token")); tok != "" && authIn.ShareToken == "" {
			authIn.ShareToken = tok
		}
		if authIn.BearerToken != "" || authIn.SessionCookie != "" || authIn.APIKey != "" || authIn.ShareToken != "" {
			if rc, err := s.authenticator.Authenticate(r.Context(), authIn); err == nil && rc.TenantID != "" {
				tenantID = rc.TenantID
			}
		}
	}
	if tenantID != "" {
		if branding, err := s.branding.ResolveBranding(r.Context(), tenantID); err == nil && len(branding.AllowedEmbedOrigins) > 0 {
			frameAncestors = "'self' " + strings.Join(branding.AllowedEmbedOrigins, " ")
		}
	}
	w.Header().Set("Content-Security-Policy", "frame-ancestors "+frameAncestors)
	s.serveIndexHTML(w, r)
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/ws/") || p == "/mcp" || strings.HasPrefix(p, "/mcp/") || strings.HasPrefix(p, "/.well-known/") || strings.HasPrefix(p, "/oauth/") {
		writeErr(w, r, platform.ErrNotFound("DFG_CORE_NOT_FOUND", "endpoint not found"))
		return
	}
	if s.cfg.StaticFS == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, fallbackIndexHTML)
		return
	}
	clean := strings.TrimPrefix(path.Clean("/"+p), "/")
	if clean == "" {
		clean = "index.html"
	}
	if f, err := s.cfg.StaticFS.Open(clean); err == nil {
		defer f.Close()
		if st, serr := f.Stat(); serr == nil && !st.IsDir() {
			if ct := mime.TypeByExtension(path.Ext(clean)); ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			if strings.HasPrefix(clean, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			data, _ := io.ReadAll(f)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
	}
	if zstData, err := fs.ReadFile(s.cfg.StaticFS, clean+".zst"); err == nil {
		if ct := mime.TypeByExtension(path.Ext(clean)); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if strings.HasPrefix(clean, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		w.Header().Set("Vary", "Accept-Encoding")
		ae := r.Header.Get("Accept-Encoding")
		if acceptsEncoding(ae, "zstd") {
			w.Header().Set("Content-Encoding", "zstd")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(zstData)
			return
		}
		if ent, ok := s.getOrDecodeSPAAsset(clean, zstData); ok {
			if acceptsEncoding(ae, "gzip") {
				w.Header().Set("Content-Encoding", "gzip")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(ent.gz)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(ent.plain)
			return
		}
	}
	if gzData, err := fs.ReadFile(s.cfg.StaticFS, clean+".gz"); err == nil {
		if ct := mime.TypeByExtension(path.Ext(clean)); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if strings.HasPrefix(clean, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		w.Header().Set("Vary", "Accept-Encoding")
		if acceptsEncoding(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(gzData)
			return
		}
		if gr, gerr := gzip.NewReader(bytes.NewReader(gzData)); gerr == nil {
			defer gr.Close()
			if plain, rerr := io.ReadAll(gr); rerr == nil {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(plain)
				return
			}
		}
	}
	s.serveIndexHTML(w, r)
}

func (s *Server) getOrDecodeSPAAsset(clean string, zstData []byte) (spaDecodedEntry, bool) {
	s.spaCacheMu.RLock()
	ent, ok := s.spaCache[clean]
	s.spaCacheMu.RUnlock()
	if ok {
		return ent, true
	}

	dec := s.spaZstdDec
	if dec == nil {
		var derr error
		dec, derr = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
		if derr != nil {
			return spaDecodedEntry{}, false
		}
		defer dec.Close()
	}
	plain, err := dec.DecodeAll(zstData, nil)
	if err != nil {
		return spaDecodedEntry{}, false
	}
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(plain)
	_ = gw.Close()
	ent = spaDecodedEntry{plain: plain, gz: gzBuf.Bytes()}

	s.spaCacheMu.Lock()
	if s.spaCache == nil {
		s.spaCache = make(map[string]spaDecodedEntry)
	}
	s.spaCache[clean] = ent
	s.spaCacheMu.Unlock()
	return ent, true
}

// acceptsEncoding reports whether Accept-Encoding permits enc (case-insensitive)
// and does not explicitly reject it via q=0 (e.g. "zstd;q=0" or "zstd; q=0.0").
func acceptsEncoding(header, enc string) bool {
	if header == "" {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		tokens := strings.Split(part, ";")
		if strings.ToLower(strings.TrimSpace(tokens[0])) != enc {
			continue
		}
		rejected := false
		for _, param := range tokens[1:] {
			param = strings.ToLower(strings.TrimSpace(param))
			if strings.HasPrefix(param, "q=") {
				qStr := strings.TrimSpace(strings.TrimPrefix(param, "q="))
				if qv, err := strconv.ParseFloat(qStr, 64); err == nil && qv <= 0 {
					rejected = true
				}
			}
		}
		if !rejected {
			return true
		}
	}
	return false
}

func (s *Server) serveIndexHTML(w http.ResponseWriter, _ *http.Request) {
	if s.cfg.StaticFS != nil {
		if data, err := fs.ReadFile(s.cfg.StaticFS, "index.html"); err == nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, fallbackIndexHTML)
}

const fallbackIndexHTML = `<!doctype html>
<html lang="zh-CN">
<head><meta charset="utf-8"><title>DiagramForge 绘界</title></head>
<body><div id="root">DiagramForge Server Running</div></body>
</html>`
