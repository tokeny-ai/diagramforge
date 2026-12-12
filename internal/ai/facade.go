package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/collab"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/reactagent"
)

// GenerateRequest corresponds to POST /api/v1/ai/generate.
type GenerateRequest struct {
	DocID            string               `json:"docId,omitempty"`
	Scene            *graph.SceneDocument `json:"scene,omitempty"`
	SelectedIDs      []string             `json:"selectedIds,omitempty"`
	Prompt           string               `json:"prompt"`
	CanvasScreenshot string               `json:"canvasScreenshot,omitempty"`
	// Images are pictures the user attached to the message (data: URLs), e.g. a photo of a
	// whiteboard or a screenshot of a diagram to rebuild on the canvas.
	Images []string `json:"images,omitempty"`
	// CanScreenshot: the client renders canvas screenshots on request (ai.screenshot_request).
	CanScreenshot bool `json:"canScreenshot,omitempty"`
	// ModelVision is the client's knowledge of whether the model accepts images (catalog flag);
	// when absent the server judges by model name.
	ModelVision *bool `json:"modelVision,omitempty"`
	// ContextWindow is the selected model's context window from the gateway catalog, if known.
	ContextWindow int           `json:"contextWindow,omitempty"`
	DiagramKind   string        `json:"diagramKind,omitempty"`
	SkillID       string        `json:"skillId,omitempty"`
	ProviderID    string        `json:"providerId,omitempty"`
	Model         string        `json:"model,omitempty"`
	Mode          string        `json:"mode,omitempty"` // auto | offline | llm
	Source        string        `json:"source,omitempty"`
	Format        string        `json:"format,omitempty"`
	Dialect       string        `json:"dialect,omitempty"`
	Title         string        `json:"title,omitempty"`
	WorkspaceID   string        `json:"workspaceId,omitempty"`
	CreateDoc     bool          `json:"createDoc,omitempty"`
	ChatHistory   []ChatMessage `json:"chatHistory,omitempty"`
}

// GenerateResult returns generated topology, compiled scene, and optional newly created doc metadata.
type GenerateResult struct {
	Engine           string               `json:"engine"`              // offline_skill | byok_llm
	AgentMode        string               `json:"agentMode,omitempty"` // react
	SkillID          string               `json:"skillId,omitempty"`
	Summary          string               `json:"summary,omitempty"`
	NoCanvasMutation bool                 `json:"noCanvasMutation,omitempty"`
	Topology         *SemanticTopologyV1  `json:"topology"`
	Scene            *graph.SceneDocument `json:"scene"`
	PreviewElements  []PreviewElement     `json:"previewElements"`
	Mutations        []collab.Mutation    `json:"mutations,omitempty"`
	DocID            string               `json:"docId,omitempty"`
	NewSeq           int64                `json:"newSeq,omitempty"`
	TxID             string               `json:"txId,omitempty"`
	Usage            *TokenUsage          `json:"usage,omitempty"`
	Steps            []AgentStepTrace     `json:"steps,omitempty"`
	Warnings         []string             `json:"warnings,omitempty"`
}

// PatchRequest corresponds to POST /api/v1/ai/patch.
type PatchRequest struct {
	DocID                string        `json:"docId"`
	Prompt               string        `json:"prompt"`
	SkillID              string        `json:"skillId,omitempty"`
	ProviderID           string        `json:"providerId,omitempty"`
	Model                string        `json:"model,omitempty"`
	Mode                 string        `json:"mode,omitempty"` // auto | offline | llm
	SelectedIDs          []string      `json:"selectedIds,omitempty"`
	Direction            string        `json:"direction,omitempty"`
	PreserveManualRoutes bool          `json:"preserveManualRoutes,omitempty"`
	ViewportCenter       *graph.Point  `json:"viewportCenter,omitempty"`
	AutoApply            bool          `json:"autoApply,omitempty"`
	ChatHistory          []ChatMessage `json:"chatHistory,omitempty"`
}

func isQuotaExceededAppErr(err error) bool {
	var ae *platform.AppError
	return errors.As(err, &ae) && (ae.HTTPStatus == 402 || ae.Code == ErrCodeQuotaExceeded)
}

// MaxUserImages bounds the pictures attached to one message.
const MaxUserImages = 4

// validateUserImages accepts up to MaxUserImages PNG/JPEG/WebP data URLs of at most 2 MB each, and
// refuses them up front when the client knows the selected model cannot read images.
func validateUserImages(images []string, modelVision *bool) error {
	if len(images) == 0 {
		return nil
	}
	if len(images) > MaxUserImages {
		return platform.NewError(http.StatusBadRequest, "DFG_AI_TOO_MANY_IMAGES", fmt.Sprintf("一次最多发送 %d 张图片", MaxUserImages), false, nil)
	}
	for _, img := range images {
		if sanitizeCanvasScreenshotDataURL(img) == "" {
			return platform.NewError(http.StatusBadRequest, "DFG_AI_IMAGE_INVALID", "图片需为 PNG、JPEG 或 WebP，且不超过 2 MB", false, nil)
		}
	}
	if modelVision != nil && !*modelVision {
		return platform.NewError(http.StatusBadRequest, "DFG_AI_MODEL_NO_VISION", "当前模型不支持识别图片，请切换到多模态模型", false, nil)
	}
	return nil
}

// modelAcceptsImages prefers the client's catalog knowledge and falls back to the model name.
func modelAcceptsImages(clientSays *bool, model string) bool {
	if clientSays != nil {
		return *clientSays
	}
	return ModelSupportsVision(model)
}

// ModelSupportsVision reports whether the given model ID natively supports multimodal image inputs.
func ModelSupportsVision(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return false
	}
	visionHints := []string{
		"gpt-4o", "gpt-4.1", "gpt-4.5", "gpt-5", "o3", "o4",
		"claude-3", "claude-4", "claude-sonnet", "claude-opus", "claude-haiku-4",
		"gemini-", "qwen-vl", "qwen2-vl", "qwen2.5-vl", "qwen3-vl", "qvq",
		"glm-4v", "glm-4.5v", "doubao-vision", "doubao-1-5-vision", "doubao-seed",
		"kimi-latest", "step-1v", "internvl", "pixtral", "llava", "-vl", "vision",
		"deepseek-flash",
	}
	for _, h := range visionHints {
		if strings.Contains(m, h) {
			return true
		}
	}
	return false
}

func (s *Service) applyProviderOverrides(p *ProviderSecret, requestedModel string) (*ProviderSecret, error) {
	if p == nil {
		return nil, nil
	}
	cp := *p
	if m := strings.TrimSpace(requestedModel); m != "" {
		if !modelNameRe.MatchString(m) {
			return nil, ErrProviderConfigInvalid("invalid_model", "invalid model identifier")
		}
		cp.Model = m
	} else if strings.TrimSpace(cp.Model) == "" && strings.TrimSpace(s.cfg.DefaultModel) != "" {
		cp.Model = strings.TrimSpace(s.cfg.DefaultModel)
	}
	if strings.TrimSpace(cp.RechargeURL) == "" && strings.TrimSpace(s.cfg.RechargeURL) != "" {
		cp.RechargeURL = strings.TrimSpace(s.cfg.RechargeURL)
	}
	return &cp, nil
}

// PatchResult returns previewed SemanticPatchV1 and compiled ghost overlay elements.
type PatchResult struct {
	Engine           string               `json:"engine"`
	AgentMode        string               `json:"agentMode,omitempty"`
	Summary          string               `json:"summary,omitempty"`
	NoCanvasMutation bool                 `json:"noCanvasMutation,omitempty"`
	DocID            string               `json:"docId"`
	BaseDocSeq       int64                `json:"baseDocSeq"`
	Patch            *SemanticPatchV1     `json:"patch,omitempty"`
	Topology         *SemanticTopologyV1  `json:"topology,omitempty"`
	Scene            *graph.SceneDocument `json:"scene,omitempty"`
	PreviewElements  []PreviewElement     `json:"previewElements"`
	Mutations        []collab.Mutation    `json:"mutations,omitempty"`
	Applied          bool                 `json:"applied"`
	NewSeq           int64                `json:"newSeq,omitempty"`
	TxID             string               `json:"txId,omitempty"`
	Usage            *TokenUsage          `json:"usage,omitempty"`
	Steps            []AgentStepTrace     `json:"steps,omitempty"`
	Warnings         []string             `json:"warnings,omitempty"`
}

// EventCallback receives streaming SSE events: ai.step | ai.delta | ai.patch | ai.audit | ai.done | ai.error.
type EventCallback func(eventType string, payload any)

// Generate generates a full architecture/ER/flowchart diagram using zero-key offline skills or a configured BYOK LLM.
func (s *Service) Generate(ctx context.Context, req GenerateRequest, onEvent EventCallback) (*GenerateResult, error) {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return nil, platform.ErrUnauthorized(ErrCodeMCPUnauthorized, "missing request context")
	}
	release, err := s.pool.Acquire(rc.TenantID)
	if err != nil {
		return nil, err
	}
	defer release()

	emit := func(ev string, data any) {
		if onEvent != nil {
			onEvent(ev, data)
		}
	}

	if len(req.Prompt) > MaxPromptBytes {
		return nil, ErrPromptTooLarge("prompt exceeds 32KB limit")
	}
	if err := validateUserImages(req.Images, req.ModelVision); err != nil {
		return nil, err
	}

	// Skill 4 direct route: ddl_or_mermaid_enhance
	if req.SkillID == "ddl_or_mermaid_enhance" || (strings.TrimSpace(req.Source) != "" && req.SkillID == "") {
		emit("ai.step", map[string]any{"stage": "parsing", "message": "正在解析 SQL DDL / Mermaid 并执行语义域聚类..."})
		src := req.Source
		if strings.TrimSpace(src) == "" {
			src = req.Prompt
		}
		enh, err := s.skills.EnhanceDDLOrMermaid(ctx, EnhanceRequest{
			Source:  src,
			Format:  req.Format,
			Dialect: req.Dialect,
			Title:   req.Title,
		})
		if err != nil {
			return nil, err
		}
		res := &GenerateResult{
			Engine:          "offline_skill",
			SkillID:         "ddl_or_mermaid_enhance",
			Topology:        enh.Topology,
			Scene:           enh.Compiled.Scene,
			PreviewElements: enh.Compiled.PreviewElements,
			Mutations:       enh.Compiled.Mutations,
			Warnings:        enh.Compiled.Warnings,
		}
		if req.CreateDoc && req.WorkspaceID != "" && s.cfg.DocGateway != nil {
			if err := s.commitGeneratedDoc(ctx, rc, req.WorkspaceID, res); err != nil {
				return nil, err
			}
		}
		emit("ai.patch", map[string]any{"applied": req.CreateDoc, "previewElements": res.PreviewElements, "topology": res.Topology})
		emit("ai.done", res)
		return res, nil
	}

	// Check whether to use BYOK / Managed LLM
	var provider *ProviderSecret
	if req.Mode != "offline" && (req.SkillID == "" || req.Mode == "llm") && s.cfg.KeyVault != nil {
		if req.ProviderID != "" {
			provider, err = s.cfg.KeyVault.GetProviderConfig(ctx, req.ProviderID)
			if err != nil {
				return nil, err
			}
		} else if req.Mode == "llm" {
			provider, err = s.cfg.KeyVault.GetDefaultProvider(ctx)
			if err != nil {
				return nil, err
			}
			if provider == nil {
				return nil, ErrProviderNotConfigured()
			}
		} else {
			// auto mode: use default provider if configured, otherwise zero-key offline skill seamlessly
			provider, _ = s.cfg.KeyVault.GetDefaultProvider(ctx)
		}
		if provider != nil {
			provider, err = s.applyProviderOverrides(provider, req.Model)
			if err != nil {
				return nil, err
			}
		}
	}

	if provider != nil {
		redactedPrompt, restoreMap, rerr := s.redactor.Redact(ctx, req.Prompt)
		if rerr != nil {
			return nil, rerr
		}
		var resID string
		if s.quotaMeter != nil {
			estTokens := int64(len(redactedPrompt)/2 + 1200)
			if rID, qerr := s.quotaMeter.ReserveCredits(ctx, estTokens); qerr != nil {
				return nil, TranslateAIError(qerr)
			} else {
				resID = rID
			}
		}
		out, gerr := s.runCanvasAgent(ctx, canvasAgentInput{
			Provider:      provider,
			LiveDoc:       s.generateCanvas(ctx, rc, req),
			SelectedIDs:   req.SelectedIDs,
			Title:         req.Title,
			DiagramKind:   req.DiagramKind,
			Screenshot:    req.CanvasScreenshot,
			Images:        req.Images,
			ViewCanvas:    req.CanScreenshot && modelAcceptsImages(req.ModelVision, provider.Model),
			ContextWindow: req.ContextWindow,
			Owner:         platformOwner{TenantID: rc.TenantID, ActorID: rc.ActorID},
			History:       req.ChatHistory,
			Prompt:        redactedPrompt,
			RestoreMap:    restoreMap,
		}, emit)
		s.settleAgentCredits(ctx, resID, out)
		if gerr == nil {
			res := &GenerateResult{
				Engine:           "byok_llm",
				AgentMode:        "react",
				Summary:          out.Summary,
				NoCanvasMutation: !out.Changed,
				Steps:            out.Steps,
				Usage:            out.usage(provider.Model),
			}
			if !out.Changed {
				emit("ai.done", res)
				return res, nil
			}
			res.Topology = out.Topology
			res.Scene = out.Compiled.Scene
			res.PreviewElements = out.Compiled.PreviewElements
			res.Mutations = out.Compiled.Mutations
			res.Warnings = out.warnings()
			if req.CreateDoc && req.WorkspaceID != "" && s.cfg.DocGateway != nil {
				if err := s.commitGeneratedDoc(ctx, rc, req.WorkspaceID, res); err != nil {
					return nil, err
				}
			}
			emit("ai.patch", map[string]any{
				"applied":         req.CreateDoc,
				"previewElements": res.PreviewElements,
				"topology":        res.Topology,
			})
			emit("ai.done", res)
			return res, nil
		}
		if gerr != nil && ctx.Err() != nil {
			// Client went away: do not burn work on the offline fallback.
			return nil, ctx.Err()
		}
		if gerr != nil && (req.Mode == "llm" || isQuotaExceededAppErr(gerr)) {
			return nil, TranslateAIError(gerr)
		}
	}

	// Default zero-key offline skill: generate_from_pattern
	emit("ai.step", map[string]any{"stage": "offline_pattern", "message": "零 API Key 离线技能引擎正在拼装行业标准拓扑并执行确定性布局..."})
	topo, compiled, err := s.skills.GenerateFromPattern(ctx, req.Prompt, req.DiagramKind)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Title) != "" {
		topo.Title = SanitizePlainText(req.Title, 120)
		compiled.Scene.Title = topo.Title
	}
	res := &GenerateResult{
		Engine:          "offline_skill",
		SkillID:         "generate_from_pattern",
		Topology:        topo,
		Scene:           compiled.Scene,
		PreviewElements: compiled.PreviewElements,
		Mutations:       compiled.Mutations,
		Warnings:        compiled.Warnings,
	}
	if req.CreateDoc && req.WorkspaceID != "" && s.cfg.DocGateway != nil {
		if err := s.commitGeneratedDoc(ctx, rc, req.WorkspaceID, res); err != nil {
			return nil, err
		}
	}
	emit("ai.patch", map[string]any{"applied": req.CreateDoc, "previewElements": res.PreviewElements, "topology": res.Topology})
	emit("ai.done", res)
	return res, nil
}

func (s *Service) commitGeneratedDoc(ctx context.Context, rc platform.RequestContext, workspaceID string, res *GenerateResult) error {
	txID := platform.NewID("tx")
	commitRes, err := createDocumentWithOpsOrdered(ctx, s.cfg.DocGateway, CreateDocRequest{
		TenantID:    rc.TenantID,
		WorkspaceID: workspaceID,
		Title:       res.Topology.Title,
		RenderStyle: res.Topology.RenderStyle,
		OwnerUserID: rc.ActorID,
	}, res.Mutations, InternalOpMeta{
		ClientOpID:    platform.NewID("cop"),
		TxID:          txID,
		TxOwnerUserID: rc.ActorID,
		OpKind:        "ai_patch",
		Source:        res.Engine,
		Summary:       "AI 生成图表: " + res.Topology.Title,
	})
	if err != nil {
		return err
	}
	res.DocID = commitRes.DocID
	res.NewSeq = commitRes.CommittedSeq
	res.TxID = txID
	return nil
}

// Patch generates a non-destructive incremental SemanticPatchV1 (or auto_beautify mutation preview) for an existing document.
func (s *Service) Patch(ctx context.Context, req PatchRequest, onEvent EventCallback) (*PatchResult, error) {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return nil, platform.ErrUnauthorized(ErrCodeMCPUnauthorized, "missing request context")
	}
	if s.cfg.DocGateway == nil {
		return nil, platform.NewError(500, "DFG_AI_INTERNAL", "doc gateway not configured", false, nil)
	}
	if len(req.Prompt) > MaxPromptBytes {
		return nil, ErrPromptTooLarge("prompt exceeds 32KB limit")
	}
	release, err := s.pool.Acquire(rc.TenantID)
	if err != nil {
		return nil, err
	}
	defer release()

	emit := func(ev string, data any) {
		if onEvent != nil {
			onEvent(ev, data)
		}
	}

	liveDoc, liveMeta, err := s.cfg.DocGateway.GetLiveDocument(ctx, req.DocID)
	if err != nil {
		return nil, err
	}

	// Offline Skill 2: auto_beautify (only trigger on explicit skillId or pure layout/beautify commands,
	// never hijack real LLM prompts like "加一个缓存层并整理连线")
	if req.SkillID == "auto_beautify" || (req.SkillID == "" && isPureBeautifyPrompt(req.Prompt)) {
		emit("ai.step", map[string]any{"stage": "beautify", "message": "正在执行一键对齐与正交避障重路由..."})
		compiled, berr := s.skills.AutoBeautify(ctx, liveDoc, BeautifyOptions{
			SelectedIDs:          req.SelectedIDs,
			Direction:            req.Direction,
			PreserveManualRoutes: req.PreserveManualRoutes,
		})
		if berr != nil {
			return nil, berr
		}
		res := &PatchResult{
			Engine:          "offline_skill",
			DocID:           req.DocID,
			BaseDocSeq:      liveMeta.LatestSeq,
			PreviewElements: compiled.PreviewElements,
			Mutations:       compiled.Mutations,
			Warnings:        compiled.Warnings,
		}
		if req.AutoApply && len(compiled.Mutations) > 0 {
			txID := platform.NewID("tx")
			cr, cerr := submitInternalOpsChunked(ctx, s.cfg.DocGateway, collab.InternalOpRequest{
				TenantID:      rc.TenantID,
				DocID:         req.DocID,
				ActorID:       rc.ActorID,
				ClientOpID:    platform.NewID("cop"),
				TxID:          txID,
				TxOwnerUserID: rc.ActorID,
				OpKind:        "layout_batch",
				Mutations:     compiled.Mutations,
			})
			if cerr != nil {
				return nil, cerr
			}
			res.Applied = true
			res.NewSeq = cr.CommittedSeq
			res.TxID = txID
		}
		emit("ai.patch", res)
		emit("ai.done", res)
		return res, nil
	}

	// Check optional BYOK / Managed LLM for semantic patching
	var provider *ProviderSecret
	if req.Mode != "offline" && s.cfg.KeyVault != nil {
		if req.ProviderID != "" {
			provider, err = s.cfg.KeyVault.GetProviderConfig(ctx, req.ProviderID)
			if err != nil {
				return nil, err
			}
		} else if req.Mode == "llm" {
			provider, err = s.cfg.KeyVault.GetDefaultProvider(ctx)
			if err != nil {
				return nil, err
			}
			if provider == nil {
				return nil, ErrProviderNotConfigured()
			}
		} else {
			provider, _ = s.cfg.KeyVault.GetDefaultProvider(ctx)
		}
		if provider != nil {
			provider, err = s.applyProviderOverrides(provider, req.Model)
			if err != nil {
				return nil, err
			}
		}
	}

	if provider != nil {
		redactedPrompt, restoreMap, rerr := s.redactor.Redact(ctx, req.Prompt)
		if rerr != nil {
			return nil, rerr
		}
		var resID string
		if s.quotaMeter != nil {
			estTokens := int64(len(redactedPrompt)/2 + 1200)
			if rID, qerr := s.quotaMeter.ReserveCredits(ctx, estTokens); qerr != nil {
				return nil, TranslateAIError(qerr)
			} else {
				resID = rID
			}
		}
		out, perr := s.runCanvasAgent(ctx, canvasAgentInput{
			Provider:    provider,
			LiveDoc:     liveDoc,
			SelectedIDs: req.SelectedIDs,
			Owner:       platformOwner{TenantID: rc.TenantID, ActorID: rc.ActorID},
			History:     req.ChatHistory,
			Prompt:      redactedPrompt,
			RestoreMap:  restoreMap,
		}, emit)
		s.settleAgentCredits(ctx, resID, out)
		if perr == nil {
			res := &PatchResult{
				Engine:           "byok_llm",
				AgentMode:        "react",
				Summary:          out.Summary,
				NoCanvasMutation: !out.Changed,
				DocID:            req.DocID,
				BaseDocSeq:       liveMeta.LatestSeq,
				Steps:            out.Steps,
				Usage:            out.usage(provider.Model),
			}
			if !out.Changed {
				emit("ai.done", res)
				return res, nil
			}
			res.Topology = out.Topology
			res.Scene = out.Compiled.Scene
			res.PreviewElements = out.Compiled.PreviewElements
			res.Mutations = out.mutationsFrom(liveDoc)
			res.Warnings = out.warnings()
			if req.AutoApply && len(res.Mutations) > 0 {
				txID := platform.NewID("tx")
				cr, cerr := submitInternalOpsChunked(ctx, s.cfg.DocGateway, collab.InternalOpRequest{
					TenantID:      rc.TenantID,
					DocID:         req.DocID,
					ActorID:       rc.ActorID,
					ClientOpID:    platform.NewID("cop"),
					TxID:          txID,
					TxOwnerUserID: rc.ActorID,
					OpKind:        "ai_patch",
					Mutations:     res.Mutations,
				})
				if cerr != nil {
					return nil, cerr
				}
				res.Applied = true
				res.NewSeq = cr.CommittedSeq
				res.TxID = txID
			}
			emit("ai.patch", res)
			emit("ai.done", res)
			return res, nil
		}
		if perr != nil && ctx.Err() != nil {
			// Client went away: do not burn work on the offline fallback.
			return nil, ctx.Err()
		}
		if perr != nil && (req.Mode == "llm" || isQuotaExceededAppErr(perr)) {
			return nil, TranslateAIError(perr)
		}
	}

	emit("ai.step", map[string]any{"stage": "offline_patch", "message": "零 Key 离线引擎正在基于现有图元生成局部增量补丁..."})
	patch := buildOfflineIncrementalPatch(liveDoc, liveMeta.LatestSeq, req.Prompt, req.SelectedIDs)

	compiled, err := CompilePatchToOps(ctx, liveDoc, patch, req.ViewportCenter, s.catalog, s.layoutEngine)
	if err != nil {
		return nil, err
	}

	res := &PatchResult{
		Engine:          "offline_skill",
		Summary:         patch.Summary,
		DocID:           req.DocID,
		BaseDocSeq:      liveMeta.LatestSeq,
		Patch:           patch,
		PreviewElements: compiled.PreviewElements,
		Mutations:       compiled.Mutations,
		Warnings:        compiled.Warnings,
	}
	if req.AutoApply {
		applyRes, aerr := s.ApplyPatch(ctx, ApplyRequest{
			DocID:          req.DocID,
			Patch:          *patch,
			ViewportCenter: req.ViewportCenter,
		})
		if aerr != nil {
			return nil, aerr
		}
		res.Applied = true
		res.NewSeq = applyRes.NewSeq
		res.TxID = applyRes.TxID
	}
	emit("ai.patch", res)
	emit("ai.done", res)
	return res, nil
}

func mergeRestoreMap(dst, src map[string]string) map[string]string {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]string, len(src))
	}
	for k, v := range src {
		if _, exists := dst[k]; !exists {
			dst[k] = v
		}
	}
	return dst
}

func (s *Service) appendRedactedChatHistory(ctx context.Context, dst []ChatMessage, history []ChatMessage, maxTurns int, restoreMap map[string]string) ([]ChatMessage, map[string]string, error) {
	sanitized := appendSanitizedChatHistory(nil, history, maxTurns)
	for _, m := range sanitized {
		redacted, rmap, err := s.redactor.Redact(ctx, m.Content)
		if err != nil {
			return dst, restoreMap, err
		}
		restoreMap = mergeRestoreMap(restoreMap, rmap)
		dst = append(dst, ChatMessage{Role: m.Role, Content: redacted})
	}
	return dst, restoreMap, nil
}

func appendSanitizedChatHistory(dst []ChatMessage, history []ChatMessage, maxTurns int) []ChatMessage {
	if len(history) == 0 || maxTurns <= 0 {
		return dst
	}
	filtered := make([]ChatMessage, 0, len(history))
	for _, m := range history {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role != "user" && role != "assistant" {
			continue
		}
		content := SanitizePlainText(m.Content, 1200)
		if content == "" {
			continue
		}
		filtered = append(filtered, ChatMessage{Role: role, Content: content})
	}
	if len(filtered) > maxTurns {
		filtered = filtered[len(filtered)-maxTurns:]
	}
	return append(dst, filtered...)
}

func isPureBeautifyPrompt(prompt string) bool {
	p := strings.TrimSpace(strings.ToLower(prompt))
	if p == "" || len([]rune(p)) > 24 {
		return false
	}
	hasBeautifyWord := strings.Contains(p, "美化") || strings.Contains(p, "对齐") || strings.Contains(p, "beautify") || strings.Contains(p, "整理") || strings.Contains(p, "排版")
	if !hasBeautifyWord {
		return false
	}
	// If the prompt asks to add/remove/modify/connect domain elements, let LLM handle it!
	for _, editKw := range []string{"加", "添", "增", "删", "改", "换", "画", "节点", "缓存", "队列", "网关", "服务", "分支", "判断", "步骤", "add", "insert", "remove", "delete", "update", "create"} {
		if strings.Contains(p, editKw) {
			return false
		}
	}
	return true
}

func buildOfflineIncrementalPatch(doc *graph.SceneDocument, baseSeq int64, prompt string, selectedIDs []string) *SemanticPatchV1 {
	lower := strings.ToLower(prompt)
	anchorID := ""
	var anchorEl *graph.Element
	if len(selectedIDs) > 0 {
		for _, sid := range selectedIDs {
			if el, ok := doc.Elements[sid]; ok && el != nil && !el.IsDeleted {
				anchorID = sid
				anchorEl = el
				break
			}
		}
	}
	if anchorID == "" {
		// Deterministic selection of first non-edge non-container node
		ids := make([]string, 0, len(doc.Elements))
		for id := range doc.Elements {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			el := doc.Elements[id]
			if el != nil && !el.IsDeleted && el.Type != "edge" && !graph.IsContainerType(el.Type) {
				anchorID = id
				anchorEl = el
				break
			}
		}
	}

	anchorLabel := "核心服务"
	if anchorEl != nil && anchorEl.Label != nil && strings.TrimSpace(anchorEl.Label.Text) != "" {
		anchorLabel = firstLine(anchorEl.Label.Text)
	}

	makeRel := func(placement string) *RelativePlacement {
		if anchorID == "" {
			return nil
		}
		return &RelativePlacement{TargetID: anchorID, Placement: placement}
	}

	patch := &SemanticPatchV1{
		SchemaVersion:      "1.0",
		BaseDocSeq:         baseSeq,
		LockExistingCoords: true,
	}
	if anchorID != "" {
		patch.AnchorElementIDs = []string{anchorID}
	}

	switch {
	case strings.Contains(lower, "高可用") || strings.Contains(lower, "主备") || strings.Contains(lower, "容灾") || strings.Contains(lower, "灾备") || strings.Contains(lower, "故障转移") || strings.Contains(lower, "failover"):
		patch.Summary = "离线增量补充：高可用主备集群与故障转移"
		n1 := TopologyNode{
			ID: "tmp_ha_1", Label: "主从灾备集群", SubLabel: "多可用区双活 / 自动故障切换",
			Shape: "rounded_rect", IconSemantic: "compute.cluster", RoleTag: "service", ReplicaHint: "ha", Tone: "green",
			RelativeTo: makeRel("right"),
		}
		n2 := TopologyNode{
			ID: "tmp_ha_2", Label: "健康检查与自动切流", SubLabel: "心跳探测 / VIP 漂移",
			Shape: "hexagon", IconSemantic: "gateway.lb", RoleTag: "gateway", ReplicaHint: "ha", Tone: "blue",
			RelativeTo: &RelativePlacement{TargetID: n1.ID, Placement: "below"},
		}
		patch.AddNodes = []TopologyNode{n1, n2}
		if anchorID != "" {
			patch.AddEdges = []TopologyEdge{
				{ID: "tmp_e_ha1", Source: anchorID, Target: n1.ID, Label: "主备同步 / 容灾", Kind: "sync", Style: "solid"},
				{ID: "tmp_e_ha2", Source: n2.ID, Target: anchorID, Label: "健康探测", Kind: "async", Style: "dashed"},
				{ID: "tmp_e_ha3", Source: n2.ID, Target: n1.ID, Label: "故障自动切流", Kind: "async", Style: "dashed"},
			}
		}
		return patch

	case strings.Contains(lower, "er") || strings.Contains(lower, "数据表") || strings.Contains(lower, "表结构") || strings.Contains(lower, "主键") || strings.Contains(lower, "外键"):
		tableName := sanitizeTableSlug(anchorLabel)
		patch.Summary = "离线增量补充：ER 数据表结构 (" + tableName + ")"
		n1 := TopologyNode{
			ID: "tmp_er_1", Label: tableName, Shape: "er_entity", IconSemantic: "db.postgres",
			RoleTag: "database", ReplicaHint: "ha", Tone: "green",
			RelativeTo: makeRel("right"),
			ERFields: []ERField{
				{Name: "id", DataType: "BIGINT", PK: true},
				{Name: "tenant_id", DataType: "VARCHAR(32)", FK: true},
				{Name: "biz_code", DataType: "VARCHAR(64)"},
				{Name: "status", DataType: "VARCHAR(24)"},
				{Name: "created_at", DataType: "TIMESTAMP"},
				{Name: "updated_at", DataType: "TIMESTAMP"},
			},
		}
		patch.AddNodes = []TopologyNode{n1}
		if anchorID != "" {
			patch.AddEdges = []TopologyEdge{
				{ID: "tmp_e_er1", Source: anchorID, Target: n1.ID, Label: "1:N 持久化映射", Kind: "er_1_n", Style: "solid"},
			}
		}
		return patch

	case strings.Contains(lower, "异常") || strings.Contains(lower, "重试") || strings.Contains(lower, "熔断") || strings.Contains(lower, "降级") || strings.Contains(lower, "人工复核") || strings.Contains(lower, "死信"):
		patch.Summary = "离线增量补充：异常重试熔断与人工复核链路"
		n1 := TopologyNode{
			ID: "tmp_err_1", Label: "异常重试与熔断", SubLabel: "指数退避 / 限流降级保护",
			Shape: "diamond", IconSemantic: "security.firewall", RoleTag: "service", ReplicaHint: "ha", Tone: "amber",
			RelativeTo: makeRel("below"),
		}
		n2 := TopologyNode{
			ID: "tmp_err_2", Label: "人工复核/死信队列", SubLabel: "DLQ 补偿与工单介入",
			Shape: "rounded_rect", IconSemantic: "biz.approval", RoleTag: "queue", ReplicaHint: "ha", Tone: "rose",
			RelativeTo: &RelativePlacement{TargetID: n1.ID, Placement: "right"},
		}
		patch.AddNodes = []TopologyNode{n1, n2}
		if anchorID != "" {
			patch.AddEdges = []TopologyEdge{
				{ID: "tmp_e_err1", Source: anchorID, Target: n1.ID, Label: "超时 / 异常捕获", Kind: "async", Style: "dashed"},
				{ID: "tmp_e_err2", Source: n1.ID, Target: n2.ID, Label: "重试耗尽转死信", Kind: "async", Style: "dashed"},
			}
		}
		return patch

	case strings.Contains(lower, "通知") || strings.Contains(lower, "告警") || strings.Contains(lower, "飞书") || strings.Contains(lower, "钉钉") || strings.Contains(lower, "监控") || strings.Contains(lower, "prometheus") || strings.Contains(lower, "observ"):
		patch.Summary = "离线增量补充：告警路由与通知中心"
		n1 := TopologyNode{
			ID: "tmp_alert_1", Label: "告警路由与通知中心", SubLabel: "Prometheus 监控 / 飞书·钉钉·值班升级",
			Shape: "rounded_rect", IconSemantic: "obs.alert", RoleTag: "monitoring", ReplicaHint: "ha", Tone: "purple",
			RelativeTo: makeRel("below"),
		}
		patch.AddNodes = []TopologyNode{n1}
		if anchorID != "" {
			patch.AddEdges = []TopologyEdge{
				{ID: "tmp_e_alert1", Source: anchorID, Target: n1.ID, Label: "Metrics / 告警上报", Kind: "async", Style: "dashed"},
			}
		}
		return patch

	case strings.Contains(lower, "展开") || strings.Contains(lower, "子主题") || strings.Contains(lower, "拆解") || strings.Contains(lower, "脑暴") || strings.Contains(lower, "细分") || strings.Contains(lower, "分支"):
		patch.Summary = fmt.Sprintf("离线增量拆解：为「%s」展开 3 个子分支", anchorLabel)
		isMindmapAnchor := false
		mmSide := "right"
		if anchorEl != nil {
			if mm, ok := anchorEl.Props["mindmap"].(map[string]any); ok && mm != nil {
				isMindmapAnchor = true
				if s, _ := mm["side"].(string); s == "left" {
					mmSide = "left"
				}
			}
		}
		if isMindmapAnchor {
			b1 := TopologyNode{
				ID: "tmp_sub_1", Label: anchorLabel + " · 核心能力", SubLabel: "关键路径与主流程",
				Shape: "rounded_rect", Tone: "blue",
				RelativeTo: makeRel(mmSide),
			}
			b2 := TopologyNode{
				ID: "tmp_sub_2", Label: anchorLabel + " · 风险与边界", SubLabel: "异常兜底与合规约束",
				Shape: "rounded_rect", Tone: "amber",
				RelativeTo: &RelativePlacement{TargetID: b1.ID, Placement: "below"},
			}
			b3 := TopologyNode{
				ID: "tmp_sub_3", Label: anchorLabel + " · 验收与指标", SubLabel: "SLO / 量化里程碑",
				Shape: "rounded_rect", Tone: "green",
				RelativeTo: &RelativePlacement{TargetID: b2.ID, Placement: "below"},
			}
			patch.AddNodes = []TopologyNode{b1, b2, b3}
			if anchorID != "" {
				patch.AddEdges = []TopologyEdge{
					{ID: "tmp_e_sub1", Source: anchorID, Target: b1.ID, Kind: "sync"},
					{ID: "tmp_e_sub2", Source: anchorID, Target: b2.ID, Kind: "sync"},
					{ID: "tmp_e_sub3", Source: anchorID, Target: b3.ID, Kind: "sync"},
				}
			}
			return patch
		}
		b1 := TopologyNode{
			ID: "tmp_sub_1", Label: anchorLabel + " · 核心能力", SubLabel: "关键路径与主流程",
			Shape: "rounded_rect", IconSemantic: "compute.service", RoleTag: "service", Tone: "blue",
			RelativeTo: makeRel("right"),
		}
		b2 := TopologyNode{
			ID: "tmp_sub_2", Label: anchorLabel + " · 风险与边界", SubLabel: "异常兜底与合规约束",
			Shape: "rounded_rect", IconSemantic: "security.auth", RoleTag: "service", Tone: "amber",
			RelativeTo: &RelativePlacement{TargetID: b1.ID, Placement: "below"},
		}
		b3 := TopologyNode{
			ID: "tmp_sub_3", Label: anchorLabel + " · 验收与指标", SubLabel: "SLO / 量化里程碑",
			Shape: "rounded_rect", IconSemantic: "obs.metrics", RoleTag: "monitoring", Tone: "green",
			RelativeTo: &RelativePlacement{TargetID: b2.ID, Placement: "below"},
		}
		patch.AddNodes = []TopologyNode{b1, b2, b3}
		if anchorID != "" {
			patch.AddEdges = []TopologyEdge{
				{ID: "tmp_e_sub1", Source: anchorID, Target: b1.ID, Label: "拆解", Kind: "sync"},
				{ID: "tmp_e_sub2", Source: anchorID, Target: b2.ID, Label: "边界", Kind: "sync"},
				{ID: "tmp_e_sub3", Source: anchorID, Target: b3.ID, Label: "度量", Kind: "sync"},
			}
		}
		return patch
	}

	node := TopologyNode{
		ID:           "tmp_add_1",
		Label:        "新增微服务节点",
		SubLabel:     "由离线 AI 副驾驶增量添加",
		Shape:        "rounded_rect",
		IconSemantic: "compute.service",
		RoleTag:      "service",
		ReplicaHint:  "ha",
		RelativeTo:   makeRel("right"),
	}
	edgeLabel := "calls"
	edgeKind := "sync"
	edgeStyle := "solid"
	switch {
	case strings.Contains(lower, "redis") || strings.Contains(lower, "缓存") || strings.Contains(lower, "cache"):
		node.Label = "Redis 分布式缓存"
		node.SubLabel = "Cache Aside / 热点抗压"
		node.Shape = "cylinder"
		node.IconSemantic = "cache.redis"
		node.RoleTag = "cache"
		node.Tone = "amber"
		edgeLabel = "Cache Read/Write"
		edgeKind = "data"
	case strings.Contains(lower, "kafka") || strings.Contains(lower, "mq") || strings.Contains(lower, "队列") || strings.Contains(lower, "rabbitmq") || strings.Contains(lower, "rocketmq"):
		node.Label = "Kafka 事件队列"
		node.SubLabel = "异步削峰解耦"
		node.IconSemantic = "mq.kafka"
		node.RoleTag = "queue"
		node.Tone = "amber"
		edgeLabel = "Async Event"
		edgeKind = "async"
		edgeStyle = "dashed"
	case strings.Contains(lower, "网关") || strings.Contains(lower, "gateway") || strings.Contains(lower, "waf"):
		node.Label = "API 安全网关"
		node.SubLabel = "WAF / JWT / 限流"
		node.Shape = "hexagon"
		node.IconSemantic = "gateway.api"
		node.RoleTag = "gateway"
		node.Tone = "purple"
		edgeLabel = "HTTPS"
	case strings.Contains(lower, "db") || strings.Contains(lower, "mysql") || strings.Contains(lower, "postgres") || strings.Contains(lower, "数据库"):
		node.Label = "PostgreSQL 高可用主从库"
		node.SubLabel = "强一致持久存储"
		node.Shape = "cylinder"
		node.IconSemantic = "db.postgres"
		node.RoleTag = "database"
		node.Tone = "green"
		edgeLabel = "SQL"
		edgeKind = "data"
	}

	patch.Summary = "离线增量添加: " + node.Label
	patch.AddNodes = []TopologyNode{node}
	if anchorID != "" {
		patch.AddEdges = []TopologyEdge{
			{ID: "tmp_edge_1", Source: anchorID, Target: node.ID, Label: edgeLabel, Kind: edgeKind, Style: edgeStyle},
		}
	}
	return patch
}

func sanitizeTableSlug(label string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(label)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if r == ' ' || r == '-' || r == '_' {
			b.WriteByte('_')
		}
	}
	slug := strings.Trim(b.String(), "_")
	if slug == "" {
		return "biz_entities"
	}
	if len(slug) > 28 {
		slug = slug[:28]
	}
	return slug + "_records"
}

// AuditDocument loads the live document and executes the 8 deterministic architecture audit rules.
func (s *Service) AuditDocument(ctx context.Context, docID string, includeQuickFix bool) (*AuditReportV1, error) {
	if s.cfg.DocGateway == nil {
		return nil, platform.NewError(500, "DFG_AI_INTERNAL", "doc gateway not configured", false, nil)
	}
	liveDoc, _, err := s.cfg.DocGateway.GetLiveDocument(ctx, docID)
	if err != nil {
		return nil, err
	}
	return s.skills.AuditArchitecture(liveDoc, includeQuickFix), nil
}

// ListProviders lists masked BYOK/Ollama providers for the caller's tenant.
func (s *Service) ListProviders(ctx context.Context) ([]ProviderSummary, error) {
	if s.cfg.KeyVault == nil {
		return []ProviderSummary{}, nil
	}
	list, err := s.cfg.KeyVault.ListProvidersMasked(ctx)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return []ProviderSummary{}, nil
	}
	return list, nil
}

// SaveProvider validates SSRF/URL/ExtraHeaders and P0 key re-entry rule before persisting via KeyVault.
func (s *Service) SaveProvider(ctx context.Context, in ProviderUpsertInput) (*ProviderSummary, error) {
	if s.cfg.KeyVault == nil {
		return nil, platform.NewError(500, "DFG_AI_INTERNAL", "key vault not configured", false, nil)
	}
	var existing *ProviderSecret
	if in.KeyID != "" {
		existing, _ = s.cfg.KeyVault.GetProviderConfig(ctx, in.KeyID)
	}
	if err := ValidateProviderUpsert(in, existing, s.llmGateway.allowPrivate, s.cfg.SaaSMode); err != nil {
		return nil, TranslateAIError(err)
	}
	return s.cfg.KeyVault.SaveProviderConfig(ctx, in)
}

// DeleteProvider revokes/deletes a BYOK provider.
func (s *Service) DeleteProvider(ctx context.Context, keyID string) error {
	if s.cfg.KeyVault == nil {
		return platform.NewError(500, "DFG_AI_INTERNAL", "key vault not configured", false, nil)
	}
	return s.cfg.KeyVault.DeleteProviderConfig(ctx, keyID)
}

// TestProvider runs an SSRF-safe connectivity probe against a configured BYOK/Ollama provider.
func (s *Service) TestProvider(ctx context.Context, keyID string) error {
	if s.cfg.KeyVault == nil {
		return platform.NewError(500, "DFG_AI_INTERNAL", "key vault not configured", false, nil)
	}
	cfg, err := s.cfg.KeyVault.GetProviderConfig(ctx, keyID)
	if err != nil {
		return err
	}
	if cfg == nil {
		return TranslateAIError(ErrProviderNotConfigured())
	}
	if strings.EqualFold(cfg.ProviderType, "openai_responses") {
		// Only the agent's streamer speaks the Responses API: probe with the same code path.
		_, err = s.newReActStreamer(cfg).StreamTurn(ctx, reactagent.StreamRequest{
			Model:     cfg.Model,
			Messages:  []reactagent.Message{{Role: reactagent.RoleUser, Content: "ping"}},
			MaxTokens: 16,
		}, nil)
	} else {
		err = s.llmGateway.HealthCheck(ctx, cfg)
	}
	if rc, ok := platform.FromContext(ctx); ok {
		status := "ok"
		if err != nil {
			status = "failed"
		}
		_ = s.auditSink.Append(ctx, ext.AuditEvent{
			TenantID: rc.TenantID, ActorID: rc.ActorID, ActorKind: rc.ActorKind,
			EventType: "ai.provider.tested", RiskLevel: "L1",
			ResourceKind: "api_key", ResourceID: keyID,
			ClientIP: rc.ClientIP, RequestID: rc.RequestID,
			Payload: map[string]any{"providerType": cfg.ProviderType, "status": status},
		})
	}
	return TranslateAIError(err)
}

// SerializeJSON helper used by handlers for SSE payload framing.
func MarshalJSONNoEscape(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}
