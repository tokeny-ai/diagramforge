package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/codec"
	"github.com/tokeny-ai/diagramforge/internal/collab"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/layout"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// MCPTemplateSummary is a decoupled template catalog summary injected from internal/server.
type MCPTemplateSummary struct {
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	NameZH      string   `json:"nameZh"`
	Category    string   `json:"category"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

// MCPTemplateInstantiateResult describes a document created from a built-in template.
type MCPTemplateInstantiateResult struct {
	DocID        string `json:"docId"`
	Title        string `json:"title"`
	TemplateSlug string `json:"templateSlug"`
	ElementCount int    `json:"elementCount"`
	FrameCount   int    `json:"frameCount"`
	Seq          int64  `json:"seq"`
}

// MCPCommentItem is a decoupled architecture review comment record.
type MCPCommentItem struct {
	ID              string  `json:"id"`
	DocID           string  `json:"docId"`
	ParentCommentID string  `json:"parentCommentId,omitempty"`
	AnchorElementID string  `json:"anchorElementId,omitempty"`
	AnchorX         float64 `json:"anchorX,omitempty"`
	AnchorY         float64 `json:"anchorY,omitempty"`
	Body            string  `json:"body"`
	Status          string  `json:"status"`
	AuthorID        string  `json:"authorId"`
	CreatedAt       int64   `json:"createdAt"`
}

func mcpExtraExtendedToolDefs() []map[string]any {
	return []map[string]any{
		{
			"name":        "list_templates",
			"description": "浏览绘界内置架构图、ER 模型、流程图与泳道图模板库（支持按分类或关键字检索）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"category": map[string]any{"type": "string", "description": "可选分类筛选（如 architecture / er / flowchart / sequence / cloud）"},
					"keyword":  map[string]any{"type": "string", "description": "可选名称或标签搜索关键字"},
				},
			},
		},
		{
			"name":        "instantiate_template",
			"description": "按 templateSlug/templateId 在当前工作空间一键套用内置模板创建可编辑架构图画布。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"templateId"},
				"properties": map[string]any{
					"templateId":  map[string]any{"type": "string", "description": "模板 slug/ID（来自 list_templates）"},
					"title":       map[string]any{"type": "string", "description": "可选自定义画布标题"},
					"workspaceId": map[string]any{"type": "string", "description": "可选目标工作空间 ID（省略时自动解析默认空间）"},
					"renderStyle": map[string]any{"type": "string", "enum": []string{"formal", "sketch"}, "description": "可选画风：formal（规范）或 sketch（手绘）"},
				},
			},
		},
		{
			"name":        "auto_layout_document",
			"description": "对指定画布运行服务端分层自动排版与正交连线防重叠美化并保存新版本。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"docId"},
				"properties": map[string]any{
					"docId":     map[string]any{"type": "string", "description": "目标画布 ID"},
					"direction": map[string]any{"type": "string", "enum": []string{"TB", "LR", "BT", "RL"}, "description": "分层排版方向（默认 TB 自上而下，可选 LR 从左到右）"},
					"nodeSep":   map[string]any{"type": "number", "description": "可选同层节点间距（px）"},
					"rankSep":   map[string]any{"type": "number", "description": "可选层级间距（px）"},
				},
			},
		},
		{
			"name":        "import_drawio",
			"description": "导入 Draw.io (.drawio / mxfile) XML 文本生成新的或写入既有绘界可编辑画布。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"xml"},
				"properties": map[string]any{
					"xml":         map[string]any{"type": "string", "description": "Draw.io mxfile/mxGraphModel XML 原文"},
					"title":       map[string]any{"type": "string", "description": "可选画布标题"},
					"workspaceId": map[string]any{"type": "string", "description": "可选目标工作空间 ID"},
					"docId":       map[string]any{"type": "string", "description": "可选既有文档 ID（省略则创建新画布）"},
				},
			},
		},
		{
			"name":        "list_snapshots",
			"description": "查看指定画布的历史版本快照列表（含快照 ID、标签、基准序号与创建时间）。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"docId"},
				"properties": map[string]any{
					"docId": map[string]any{"type": "string", "description": "画布 ID"},
					"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "最多返回条数（默认 20）"},
				},
			},
		},
		{
			"name":        "create_snapshot",
			"description": "为指定画布创建一个带标签的里程碑版本快照，便于架构评审前留档或随时回滚。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"docId", "label"},
				"properties": map[string]any{
					"docId":       map[string]any{"type": "string", "description": "画布 ID"},
					"label":       map[string]any{"type": "string", "description": "快照里程碑名称（如“评审前基线 v1”）"},
					"description": map[string]any{"type": "string", "description": "可选快照说明"},
					"isPinned":    map[string]any{"type": "boolean", "description": "是否置顶保护不被自动清理（默认 true）"},
				},
			},
		},
		{
			"name":        "manage_comments",
			"description": "读取画布架构评审意见（action=list）或在画布/指定节点追加评审评论（action=add）。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"docId"},
				"properties": map[string]any{
					"docId":           map[string]any{"type": "string", "description": "画布 ID"},
					"action":          map[string]any{"type": "string", "enum": []string{"list", "add"}, "description": "操作类型，默认 list"},
					"content":         map[string]any{"type": "string", "description": "action=add 时必填的评论正文"},
					"nodeId":          map[string]any{"type": "string", "description": "可选锚定元素/节点 ID"},
					"parentCommentId": map[string]any{"type": "string", "description": "可选回复的父评论 ID"},
					"status":          map[string]any{"type": "string", "description": "action=list 可选状态过滤（open/resolved）"},
				},
			},
		},
	}
}

func isExtraStructuredTool(name string) bool {
	switch name {
	case "list_workspaces", "list_documents", "audit_architecture",
		"list_templates", "instantiate_template", "auto_layout_document",
		"import_drawio", "list_snapshots", "create_snapshot", "manage_comments":
		return true
	default:
		return false
	}
}

func (h *MCPHandler) dispatchExtraExtendedTool(ctx context.Context, name string, rawArgs json.RawMessage, keyRec *MCPKeyRecord) (handled bool, textSummary string, structured any, docIDAudit, txIDAudit string, err error) {
	switch name {
	case "list_templates":
		t, s, e := h.toolListTemplates(ctx, rawArgs, keyRec)
		return true, t, s, "", "", e
	case "instantiate_template":
		t, s, d, e := h.toolInstantiateTemplate(ctx, rawArgs, keyRec)
		return true, t, s, d, "", e
	case "auto_layout_document":
		t, s, d, tx, e := h.toolAutoLayoutDocument(ctx, rawArgs, keyRec)
		return true, t, s, d, tx, e
	case "import_drawio":
		t, s, d, tx, e := h.toolImportDrawio(ctx, rawArgs, keyRec)
		return true, t, s, d, tx, e
	case "list_snapshots":
		t, s, d, e := h.toolListSnapshots(ctx, rawArgs, keyRec)
		return true, t, s, d, "", e
	case "create_snapshot":
		t, s, d, e := h.toolCreateSnapshot(ctx, rawArgs, keyRec)
		return true, t, s, d, "", e
	case "manage_comments":
		t, s, d, e := h.toolManageComments(ctx, rawArgs, keyRec)
		return true, t, s, d, "", e
	default:
		return false, "", nil, "", "", nil
	}
}

func (h *MCPHandler) toolListTemplates(ctx context.Context, rawArgs json.RawMessage, keyRec *MCPKeyRecord) (string, any, error) {
	if !hasStrictScope(keyRec.Scopes, "doc:read") {
		return "", nil, platform.ErrForbidden(ErrCodeMCPScopeDenied, "doc:read scope required", map[string]any{"reason": "read_scope_required"})
	}
	if h.cfg.ListTemplates == nil {
		return "", nil, platform.NewError(http.StatusNotImplemented, "DFG_MCP_NOT_CONFIGURED", "template catalog is not wired", false, nil)
	}
	var args struct {
		Category string `json:"category"`
		Keyword  string `json:"keyword"`
	}
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args)
	}
	items, err := h.cfg.ListTemplates(ctx, strings.TrimSpace(args.Category), strings.TrimSpace(args.Keyword))
	if err != nil {
		return "", nil, err
	}
	if items == nil {
		items = []MCPTemplateSummary{}
	}
	return fmt.Sprintf("共返回 %d 个内置模板。", len(items)), map[string]any{"total": len(items), "templates": items}, nil
}

func (h *MCPHandler) toolInstantiateTemplate(ctx context.Context, rawArgs json.RawMessage, keyRec *MCPKeyRecord) (string, any, string, error) {
	if !hasStrictScope(keyRec.Scopes, "doc:write") {
		return "", nil, "", platform.ErrForbidden(ErrCodeMCPScopeDenied, "doc:write scope required", map[string]any{"reason": "write_scope_required"})
	}
	if len(keyRec.DocIDs) > 0 {
		return "", nil, "", platform.ErrForbidden(ErrCodeMCPScopeDenied, "doc-restricted MCP key cannot create new documents", map[string]any{"reason": "doc_allowlist_cannot_create"})
	}
	if h.cfg.InstantiateTemplate == nil {
		return "", nil, "", platform.NewError(http.StatusNotImplemented, "DFG_MCP_NOT_CONFIGURED", "template instantiation is not wired", false, nil)
	}
	var args struct {
		TemplateID   string `json:"templateId"`
		TemplateSlug string `json:"templateSlug"`
		Title        string `json:"title"`
		WorkspaceID  string `json:"workspaceId"`
		RenderStyle  string `json:"renderStyle"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return "", nil, "", platform.ErrBadRequest("DFG_MCP_INVALID_PARAMS", "invalid instantiate_template arguments", nil)
	}
	slug := strings.TrimSpace(args.TemplateID)
	if slug == "" {
		slug = strings.TrimSpace(args.TemplateSlug)
	}
	if slug == "" {
		return "", nil, "", platform.ErrBadRequest("DFG_MCP_INVALID_PARAMS", "templateId is required", nil)
	}
	wsID := strings.TrimSpace(args.WorkspaceID)
	if wsID == "" {
		wsID = h.resolveDefaultWorkspaceID(ctx, keyRec, true)
	}
	if !h.checkWorkspaceAllowedByKey(keyRec, wsID) {
		return "", nil, "", platform.NewError(http.StatusNotFound, ErrCodeMCPResourceNotFound, "workspace not accessible", false, map[string]any{"reason": "workspace_not_in_allowlist"})
	}
	if !roleSatisfies(h.resolveWorkspaceRole(keyRec, wsID), true) {
		return "", nil, "", platform.ErrForbidden(ErrCodeMCPScopeDenied, "editor role required", map[string]any{"reason": "write_scope_required"})
	}
	res, err := h.cfg.InstantiateTemplate(ctx, keyRec.TenantID, wsID, keyRec.OwnerUserID, slug, SanitizePlainText(args.Title, 120), strings.TrimSpace(args.RenderStyle))
	if err != nil {
		return "", nil, "", err
	}
	base := strings.TrimRight(h.cfg.ApprovalBaseURL, "/")
	if base == "" {
		base = "http://127.0.0.1:8088"
	}
	out := map[string]any{
		"docId":        res.DocID,
		"title":        res.Title,
		"templateSlug": res.TemplateSlug,
		"elementCount": res.ElementCount,
		"frameCount":   res.FrameCount,
		"newSeq":       res.Seq,
		"viewUrl":      fmt.Sprintf("%s/editor/%s", base, res.DocID),
	}
	return fmt.Sprintf("已套用模板 %s 创建画布 %s（%d 个元素）。", res.TemplateSlug, res.DocID, res.ElementCount), out, res.DocID, nil
}

func mcpLayoutPatchToMutations(doc *graph.SceneDocument, patch layout.LayoutPatch) []collab.Mutation {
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

func (h *MCPHandler) toolAutoLayoutDocument(ctx context.Context, rawArgs json.RawMessage, keyRec *MCPKeyRecord) (string, any, string, string, error) {
	var args struct {
		DocID     string  `json:"docId"`
		Direction string  `json:"direction"`
		NodeSep   float64 `json:"nodeSep"`
		RankSep   float64 `json:"rankSep"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.DocID) == "" {
		return "", nil, "", "", platform.ErrBadRequest("DFG_MCP_INVALID_PARAMS", "docId is required", nil)
	}
	doc, _, err := h.authorizeDocAccess(ctx, keyRec, args.DocID, true)
	if err != nil {
		return "", nil, args.DocID, "", err
	}
	dir := layout.DirTB
	switch strings.ToUpper(strings.TrimSpace(args.Direction)) {
	case "LR":
		dir = layout.DirLR
	case "BT":
		dir = layout.DirBT
	case "RL":
		dir = layout.DirRL
	}
	opts := layout.AutoLayoutOptions{
		NodeSep: args.NodeSep,
		RankSep: args.RankSep,
	}
	res, err := h.svc.layoutEngine.AutoLayout(ctx, layout.AutoLayoutRequest{
		Graph:     layout.FromSceneDocument(doc),
		Direction: dir,
		Options:   opts,
	})
	if err != nil {
		return "", nil, args.DocID, "", err
	}
	muts := mcpLayoutPatchToMutations(doc, res.Patch)
	txID := platform.NewID("tx")
	var newSeq int64
	if len(muts) > 0 {
		commitRes, cerr := submitInternalOpsChunked(ctx, h.svc.cfg.DocGateway, collab.InternalOpRequest{
			TenantID:      keyRec.TenantID,
			DocID:         args.DocID,
			ActorID:       keyRec.KeyID,
			ClientOpID:    platform.NewID("cop"),
			TxID:          txID,
			TxOwnerUserID: keyRec.OwnerUserID,
			OpKind:        "layout_batch",
			Mutations:     muts,
		})
		if cerr != nil {
			return "", nil, args.DocID, "", cerr
		}
		newSeq = commitRes.CommittedSeq
	}
	out := map[string]any{
		"docId":            args.DocID,
		"direction":        string(dir),
		"updatedNodes":     len(res.Patch.Nodes),
		"updatedEdges":     len(res.Patch.Edges),
		"appliedMutations": len(muts),
		"newSeq":           newSeq,
		"txId":             txID,
		"stats":            res.Stats,
	}
	return fmt.Sprintf("已完成画布 %s 自动分层排版（方向 %s，重排 %d 节点 / %d 连线）。", args.DocID, dir, len(res.Patch.Nodes), len(res.Patch.Edges)), out, args.DocID, txID, nil
}

func (h *MCPHandler) toolImportDrawio(ctx context.Context, rawArgs json.RawMessage, keyRec *MCPKeyRecord) (string, any, string, string, error) {
	if !hasStrictScope(keyRec.Scopes, "doc:write") {
		return "", nil, "", "", platform.ErrForbidden(ErrCodeMCPScopeDenied, "doc:write scope required", map[string]any{"reason": "write_scope_required"})
	}
	var args struct {
		WorkspaceID string `json:"workspaceId"`
		DocID       string `json:"docId"`
		Title       string `json:"title"`
		XML         string `json:"xml"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return "", nil, "", "", platform.ErrBadRequest("DFG_MCP_INVALID_PARAMS", "invalid import_drawio arguments", nil)
	}
	rawXML := strings.TrimSpace(args.XML)
	if rawXML == "" {
		return "", nil, "", "", platform.ErrBadRequest("DFG_MCP_INVALID_PARAMS", "xml is required", nil)
	}
	if len(rawXML) > codec.MaxDrawioRawBytes {
		return "", nil, "", "", ErrPromptTooLarge("drawio XML exceeds size limit")
	}

	var wsID string
	if args.DocID != "" {
		if _, _, err := h.authorizeDocAccess(ctx, keyRec, args.DocID, true); err != nil {
			return "", nil, args.DocID, "", err
		}
	} else {
		if len(keyRec.DocIDs) > 0 {
			return "", nil, "", "", platform.ErrForbidden(ErrCodeMCPScopeDenied, "doc-restricted MCP key cannot create new documents", map[string]any{"reason": "doc_allowlist_cannot_create"})
		}
		wsID = strings.TrimSpace(args.WorkspaceID)
		if wsID == "" {
			wsID = h.resolveDefaultWorkspaceID(ctx, keyRec, true)
		}
		if !h.checkWorkspaceAllowedByKey(keyRec, wsID) {
			return "", nil, "", "", platform.NewError(http.StatusNotFound, ErrCodeMCPResourceNotFound, "workspace not accessible", false, map[string]any{"reason": "workspace_not_in_allowlist"})
		}
		if !roleSatisfies(h.resolveWorkspaceRole(keyRec, wsID), true) {
			return "", nil, "", "", platform.ErrForbidden(ErrCodeMCPScopeDenied, "editor role required", map[string]any{"reason": "write_scope_required"})
		}
	}

	impRes, err := h.svc.codecService.ImportDrawio(ctx, []byte(rawXML), codec.ImportOptions{
		Title: SanitizePlainText(args.Title, 120),
	})
	if err != nil {
		return "", nil, "", "", err
	}
	muts := collab.SceneDocumentToMutations(impRes.Scene)
	txID := platform.NewID("tx")
	base := strings.TrimRight(h.cfg.ApprovalBaseURL, "/")
	if base == "" {
		base = "http://127.0.0.1:8088"
	}

	if args.DocID != "" {
		commitRes, cerr := submitInternalOpsChunked(ctx, h.svc.cfg.DocGateway, collab.InternalOpRequest{
			TenantID:      keyRec.TenantID,
			DocID:         args.DocID,
			ActorID:       keyRec.KeyID,
			ClientOpID:    platform.NewID("cop"),
			TxID:          txID,
			TxOwnerUserID: keyRec.OwnerUserID,
			OpKind:        "import",
			Mutations:     muts,
		})
		if cerr != nil {
			return "", nil, args.DocID, "", cerr
		}
		out := map[string]any{
			"docId":     args.DocID,
			"nodeCount": impRes.Stats.Nodes,
			"edgeCount": impRes.Stats.Edges,
			"newSeq":    commitRes.CommittedSeq,
			"txId":      txID,
			"viewUrl":   fmt.Sprintf("%s/editor/%s", base, args.DocID),
		}
		return fmt.Sprintf("已将 Draw.io 图表导入文档 %s（%d 节点，%d 连线）。", args.DocID, impRes.Stats.Nodes, impRes.Stats.Edges), out, args.DocID, txID, nil
	}

	title := impRes.Scene.Title
	if strings.TrimSpace(args.Title) != "" {
		title = SanitizePlainText(args.Title, 120)
	}
	if title == "" {
		title = "Draw.io 导入图表"
	}
	commitRes, err := createDocumentWithOpsOrdered(ctx, h.svc.cfg.DocGateway, CreateDocRequest{
		TenantID:    keyRec.TenantID,
		WorkspaceID: wsID,
		Title:       title,
		RenderStyle: "formal",
		OwnerUserID: keyRec.OwnerUserID,
	}, muts, InternalOpMeta{
		ClientOpID:    platform.NewID("cop"),
		TxID:          txID,
		TxOwnerUserID: keyRec.OwnerUserID,
		OpKind:        "import",
		Source:        "mcp",
		Summary:       "MCP: 导入 Draw.io 图表 " + title,
	})
	if err != nil {
		return "", nil, "", "", err
	}
	out := map[string]any{
		"docId":     commitRes.DocID,
		"title":     title,
		"nodeCount": impRes.Stats.Nodes,
		"edgeCount": impRes.Stats.Edges,
		"newSeq":    commitRes.CommittedSeq,
		"txId":      txID,
		"viewUrl":   fmt.Sprintf("%s/editor/%s", base, commitRes.DocID),
	}
	return fmt.Sprintf("已从 Draw.io XML 创建画布 %s（%d 节点，%d 连线）。", commitRes.DocID, impRes.Stats.Nodes, impRes.Stats.Edges), out, commitRes.DocID, txID, nil
}

func (h *MCPHandler) toolListSnapshots(ctx context.Context, rawArgs json.RawMessage, keyRec *MCPKeyRecord) (string, any, string, error) {
	var args struct {
		DocID string `json:"docId"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.DocID) == "" {
		return "", nil, "", platform.ErrBadRequest("DFG_MCP_INVALID_PARAMS", "docId is required", nil)
	}
	if _, _, err := h.authorizeDocAccess(ctx, keyRec, args.DocID, false); err != nil {
		return "", nil, args.DocID, err
	}
	if h.cfg.ListSnapshots == nil {
		return "", nil, args.DocID, platform.NewError(http.StatusNotImplemented, "DFG_MCP_NOT_CONFIGURED", "snapshot listing is not wired", false, nil)
	}
	limit := args.Limit
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	snaps, err := h.cfg.ListSnapshots(ctx, keyRec.TenantID, args.DocID, limit)
	if err != nil {
		return "", nil, args.DocID, err
	}
	if snaps == nil {
		snaps = []collab.SnapshotMeta{}
	}
	return fmt.Sprintf("文档 %s 共有 %d 个历史快照。", args.DocID, len(snaps)), map[string]any{
		"docId":     args.DocID,
		"total":     len(snaps),
		"snapshots": snaps,
	}, args.DocID, nil
}

func (h *MCPHandler) toolCreateSnapshot(ctx context.Context, rawArgs json.RawMessage, keyRec *MCPKeyRecord) (string, any, string, error) {
	var args struct {
		DocID       string `json:"docId"`
		Label       string `json:"label"`
		Description string `json:"description"`
		IsPinned    *bool  `json:"isPinned"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.DocID) == "" {
		return "", nil, "", platform.ErrBadRequest("DFG_MCP_INVALID_PARAMS", "docId is required", nil)
	}
	label := SanitizePlainText(args.Label, 120)
	if label == "" {
		return "", nil, "", platform.ErrBadRequest("DFG_MCP_INVALID_PARAMS", "label is required", nil)
	}
	if _, _, err := h.authorizeDocAccess(ctx, keyRec, args.DocID, true); err != nil {
		return "", nil, args.DocID, err
	}
	if h.cfg.CreateSnapshot == nil {
		return "", nil, args.DocID, platform.NewError(http.StatusNotImplemented, "DFG_MCP_NOT_CONFIGURED", "snapshot creation is not wired", false, nil)
	}
	pinned := true
	if args.IsPinned != nil {
		pinned = *args.IsPinned
	}
	meta, err := h.cfg.CreateSnapshot(ctx, collab.CreateSnapshotRequest{
		TenantID:    keyRec.TenantID,
		DocID:       args.DocID,
		Kind:        "manual",
		Label:       label,
		Description: SanitizePlainText(args.Description, 500),
		CreatedBy:   keyRec.OwnerUserID,
		IsPinned:    pinned,
	})
	if err != nil {
		return "", nil, args.DocID, err
	}
	return fmt.Sprintf("已为文档 %s 创建里程碑快照 %s（%s）。", args.DocID, meta.ID, meta.Label), map[string]any{
		"docId":    args.DocID,
		"snapshot": meta,
	}, args.DocID, nil
}

func (h *MCPHandler) toolManageComments(ctx context.Context, rawArgs json.RawMessage, keyRec *MCPKeyRecord) (string, any, string, error) {
	var args struct {
		DocID           string `json:"docId"`
		Action          string `json:"action"`
		Content         string `json:"content"`
		NodeID          string `json:"nodeId"`
		ParentCommentID string `json:"parentCommentId"`
		Status          string `json:"status"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.DocID) == "" {
		return "", nil, "", platform.ErrBadRequest("DFG_MCP_INVALID_PARAMS", "docId is required", nil)
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	if action == "" {
		action = "list"
	}
	switch action {
	case "list":
		if _, _, err := h.authorizeDocAccess(ctx, keyRec, args.DocID, false); err != nil {
			return "", nil, args.DocID, err
		}
		if h.cfg.ListComments == nil {
			return "", nil, args.DocID, platform.NewError(http.StatusNotImplemented, "DFG_MCP_NOT_CONFIGURED", "comment listing is not wired", false, nil)
		}
		items, err := h.cfg.ListComments(ctx, keyRec.TenantID, args.DocID, strings.TrimSpace(args.Status), strings.TrimSpace(args.NodeID))
		if err != nil {
			return "", nil, args.DocID, err
		}
		if items == nil {
			items = []MCPCommentItem{}
		}
		return fmt.Sprintf("文档 %s 共有 %d 条评审评论。", args.DocID, len(items)), map[string]any{
			"docId":    args.DocID,
			"total":    len(items),
			"comments": items,
		}, args.DocID, nil
	case "add":
		if _, _, err := h.authorizeDocAccess(ctx, keyRec, args.DocID, true); err != nil {
			return "", nil, args.DocID, err
		}
		if h.cfg.AddComment == nil {
			return "", nil, args.DocID, platform.NewError(http.StatusNotImplemented, "DFG_MCP_NOT_CONFIGURED", "comment creation is not wired", false, nil)
		}
		body := strings.TrimSpace(args.Content)
		if body == "" {
			return "", nil, args.DocID, platform.ErrBadRequest("DFG_MCP_INVALID_PARAMS", "content is required for action=add", nil)
		}
		item, err := h.cfg.AddComment(ctx, keyRec.TenantID, args.DocID, keyRec.OwnerUserID, strings.TrimSpace(args.NodeID), strings.TrimSpace(args.ParentCommentID), body)
		if err != nil {
			return "", nil, args.DocID, err
		}
		return fmt.Sprintf("已在文档 %s 添加评审评论 %s。", args.DocID, item.ID), map[string]any{
			"docId":   args.DocID,
			"comment": item,
		}, args.DocID, nil
	default:
		return "", nil, args.DocID, platform.ErrBadRequest("DFG_MCP_INVALID_PARAMS", "action must be list or add", nil)
	}
}
