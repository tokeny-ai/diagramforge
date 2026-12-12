package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/reactagent"
)

// AgentStepTrace records one observable ReAct turn/tool action for SSE streaming & Tokeny-style process disclosure rows.
type AgentStepTrace struct {
	ID         string   `json:"id,omitempty"`
	Turn       int      `json:"turn"`
	Kind       string   `json:"kind"` // think | tool | verify | repair | finalize
	Tool       string   `json:"tool,omitempty"`
	Title      string   `json:"title,omitempty"`
	Message    string   `json:"message"`
	Details    []string `json:"details,omitempty"`
	Score      int      `json:"score,omitempty"`
	DurationMs int64    `json:"durationMs,omitempty"`
	IsError    bool     `json:"isError,omitempty"`
}

// DiagramQualityIssue describes one deterministic structural or visual defect on a compiled diagram.
type DiagramQualityIssue struct {
	RuleID      string   `json:"ruleId"`
	Severity    string   `json:"severity"` // critical | high | medium
	Message     string   `json:"message"`
	AffectedIDs []string `json:"affectedIds,omitempty"`
}

// DiagramQualityReport summarizes deterministic post-compilation quality verification.
type DiagramQualityReport struct {
	DiagramKind string `json:"diagramKind"`
	Score       int    `json:"score"`  // 0..100
	Passed      bool   `json:"passed"` // true when zero critical/high issues
	NodeCount   int    `json:"nodeCount"`
	EdgeCount   int    `json:"edgeCount"`
	GroupCount  int    `json:"groupCount"`
	Overlaps    int    `json:"overlaps"`
	// Connector readability metrics measured on the routed scene.
	Crossings         int                   `json:"edgeCrossings"`
	EdgesThroughNodes int                   `json:"edgesThroughNodes"`
	DegradedEdges     int                   `json:"degradedEdges"`
	MaxNodeDegree     int                   `json:"maxNodeDegree"`
	Issues            []DiagramQualityIssue `json:"issues,omitempty"`
}

// blockingIssueCount counts critical/high issues (the ones that fail the quality gate).
func (r DiagramQualityReport) blockingIssueCount() int {
	n := 0
	for _, iss := range r.Issues {
		if iss.Severity == "critical" || iss.Severity == "high" {
			n++
		}
	}
	return n
}

// ============================================================================
// 1. SSRF-Safe & Circuit-Breaker-Guarded ModelStreamer Bridge
// ============================================================================

type diagramForgeStreamer struct {
	gw       *LLMGateway
	provider *ProviderSecret
	inner    reactagent.ModelStreamer
}

func (s *Service) newReActStreamer(provider *ProviderSecret) reactagent.ModelStreamer {
	gw := s.llmGateway
	// http.Client.Timeout bounds the whole body read and would cut long streams (thinking models,
	// big drawings) mid-answer; streaming calls are bounded by their context and the idle timeout.
	streamClient := *gw.client
	streamClient.Timeout = 0
	inner := reactagent.NewProviderStreamer(reactagent.ProviderConfig{
		Protocol:         provider.ProviderType,
		BaseURL:          provider.BaseURL,
		APIKey:           provider.APIKey,
		ExtraHeaders:     provider.ExtraHeaders,
		HTTPClient:       &streamClient,
		MaxResponseBytes: MaxUpstreamBodyBytes,
		IdleTimeout:      providerIdleTimeout(provider),
		PrepareContext: func(reqCtx context.Context, _ string) (context.Context, error) {
			var (
				trustedU    *url.URL
				trustedPort uint16
				useTrusted  bool
			)
			if provider.Managed && gw.trusted != nil {
				trustedU, trustedPort, useTrusted = gw.trusted.AllowsURL(provider.BaseURL)
			}
			if !useTrusted {
				if _, err := ValidateProviderURL(provider.BaseURL, gw.allowPrivate, gw.saasMode); err != nil {
					return nil, err
				}
			}
			if err := ValidateExtraHeaders(provider.ExtraHeaders); err != nil {
				return nil, err
			}
			if useTrusted && trustedU != nil {
				reqCtx = withTrustedDialTarget(reqCtx, trustedU.Hostname(), trustedPort)
			}
			return reqCtx, nil
		},
		MapHTTPError: func(status int, body []byte) error {
			return mapUpstreamHTTPErrorWithCfg(status, body, provider)
		},
	})
	return &diagramForgeStreamer{
		gw:       gw,
		provider: provider,
		inner:    inner,
	}
}

func (d *diagramForgeStreamer) StreamTurn(
	ctx context.Context,
	req reactagent.StreamRequest,
	onChunk func(reactagent.StreamChunk),
) (*reactagent.StreamResponse, error) {
	if d.provider == nil {
		return nil, ErrProviderNotConfigured()
	}
	cbKey := d.provider.TenantID + ":" + d.provider.KeyID
	if !d.gw.breaker.Allow(cbKey) {
		return nil, ErrProviderCircuitOpen()
	}
	// The provider timeout bounds silence (IdleTimeout), not the whole answer: a long but steadily
	// streaming call is fine up to reactCallMaxDuration.
	timeout := reactCallMaxDuration

	// pi-style auto-retry for transient upstream failures (429 / 5xx / timeouts / dropped
	// connections), but only while nothing has streamed yet: replaying a turn after deltas
	// reached the client would duplicate text and tool previews in the live UI.
	for attempt := 0; ; attempt++ {
		streamed := false
		resp, err := d.streamOnce(ctx, timeout, req, func(ch reactagent.StreamChunk) {
			streamed = true
			if onChunk != nil {
				onChunk(ch)
			}
		})
		if err == nil {
			d.gw.breaker.RecordSuccess(cbKey)
			return resp, nil
		}
		unwrapped := unwrapNetErr(err)
		if errors.Is(err, reactagent.ErrContextOverflow) {
			// Keep the marker: the agent loop compacts its context and retries on it.
			return nil, err
		}
		if !streamed && attempt < reactStreamMaxRetries && ctx.Err() == nil && isRetryableUpstreamErr(unwrapped) {
			delay := reactStreamRetryBaseDelay << attempt
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
			continue
		}
		if shouldTripBreaker(unwrapped) {
			d.gw.breaker.RecordFailure(cbKey)
		}
		return nil, unwrapped
	}
}

func (d *diagramForgeStreamer) streamOnce(
	ctx context.Context,
	timeout time.Duration,
	req reactagent.StreamRequest,
	onChunk func(reactagent.StreamChunk),
) (*reactagent.StreamResponse, error) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return d.inner.StreamTurn(callCtx, req, onChunk)
}

const reactStreamMaxRetries = 2

// reactCallMaxDuration caps one streaming model call; silence is caught much earlier by the idle timeout.
const reactCallMaxDuration = 15 * time.Minute

// providerIdleTimeout is how long a model call may stay silent: the provider's configured timeout
// (thinking models can pause before the first token), 90 s by default, within [30 s, 5 min].
func providerIdleTimeout(p *ProviderSecret) time.Duration {
	if p.TimeoutSec <= 0 {
		return 90 * time.Second
	}
	return min(max(time.Duration(p.TimeoutSec)*time.Second, 30*time.Second), 5*time.Minute)
}

// reactStreamRetryBaseDelay doubles per attempt (0.8s, 1.6s); a var so tests can shorten it.
var reactStreamRetryBaseDelay = 800 * time.Millisecond

// isRetryableUpstreamErr reports transient provider failures worth one more attempt.
// Quota, auth, SSRF and schema errors are deterministic and never retried.
func isRetryableUpstreamErr(err error) bool {
	var ae *platform.AppError
	if errors.As(err, &ae) {
		return ae.Retryable
	}
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, reactagent.ErrStreamIdle)
}

// ============================================================================
// 2. Deterministic Flowchart / Diagram Sanitizer & Quality Self-Inspector
// ============================================================================

var (
	flowStartKeywords    = []string{"开始", "起点", "发起", "启动", "进入流程", "提交申请", "用户提交", "start", "begin"}
	flowEndKeywords      = []string{"结束", "完成", "闭环", "终止", "归档", "关闭", "流程结束", "end", "finish", "done", "complete"}
	flowDecisionKeywords = []string{"是否", "能否", "判断", "审核通过", "审批通过", "校验通过", "满足条件", "检查结果"}
)

func containsAnyKeywordCI(text string, keywords []string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	for _, kw := range keywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// SanitizeTopologyForKind normalizes flowchart/swimlane shapes and strips spurious architecture icons
// from geometric control nodes so decision diamonds, start/end capsules, and I/O parallelograms
// always compile as crisp vector geometric shapes rather than microservice icon cards.
func SanitizeTopologyForKind(topo *SemanticTopologyV1) {
	if topo == nil {
		return
	}
	kind := strings.ToLower(strings.TrimSpace(topo.DiagramKind))
	if kind != "flowchart" && kind != "swimlane" {
		return
	}
	if kind == "flowchart" && strings.TrimSpace(topo.Direction) == "" {
		topo.Direction = "TB"
	}

	inDeg := make(map[string]int, len(topo.Nodes))
	outDeg := make(map[string]int, len(topo.Nodes))
	for _, e := range topo.Edges {
		outDeg[e.Source]++
		inDeg[e.Target]++
	}

	for i := range topo.Nodes {
		n := &topo.Nodes[i]
		sh := canonicalCanvasShapeKind(n.Shape)
		lbl := strings.TrimSpace(n.Label)

		if outDeg[n.ID] >= 2 && sh == "rounded_rect" {
			if strings.HasSuffix(lbl, "?") || strings.HasSuffix(lbl, "？") || containsAnyKeywordCI(lbl, flowDecisionKeywords) {
				n.Shape = "diamond"
				sh = "diamond"
			}
		}
		if inDeg[n.ID] == 0 && outDeg[n.ID] > 0 && sh == "rounded_rect" && containsAnyKeywordCI(lbl, flowStartKeywords) {
			n.Shape = "stadium"
			sh = "stadium"
		}
		if outDeg[n.ID] == 0 && inDeg[n.ID] > 0 && sh == "rounded_rect" && containsAnyKeywordCI(lbl, flowEndKeywords) {
			n.Shape = "stadium"
			sh = "stadium"
		}

		if kind == "flowchart" {
			switch sh {
			case "diamond", "stadium", "parallelogram", "document", "ellipse", "triangle", "subroutine", "rounded_rect", "rectangle":
				n.IconSemantic = ""
			}
		} else if kind == "swimlane" {
			switch sh {
			case "diamond", "stadium", "parallelogram", "document", "ellipse", "triangle":
				n.IconSemantic = ""
			}
		}

		if n.Tone == "" || n.Tone == "neutral" {
			switch sh {
			case "diamond":
				n.Tone = "amber"
			case "stadium":
				if outDeg[n.ID] == 0 && inDeg[n.ID] > 0 {
					n.Tone = "emerald"
				} else {
					n.Tone = "blue"
				}
			case "parallelogram":
				n.Tone = "cyan"
			}
		}
	}
}

// InspectDiagramQuality runs deterministic post-layout structural & visual checks on a compiled topology.
func (s *Service) InspectDiagramQuality(topo *SemanticTopologyV1, compiled *CompiledResult) DiagramQualityReport {
	rep := DiagramQualityReport{
		Score: 100,
	}
	if topo == nil {
		rep.Score = 0
		return rep
	}
	kind := strings.ToLower(strings.TrimSpace(topo.DiagramKind))
	rep.DiagramKind = kind
	rep.NodeCount = len(topo.Nodes)
	rep.EdgeCount = len(topo.Edges)
	rep.GroupCount = len(topo.Groups)

	addIssue := func(ruleID, severity, msg string, ids ...string) {
		rep.Issues = append(rep.Issues, DiagramQualityIssue{
			RuleID:      ruleID,
			Severity:    severity,
			Message:     msg,
			AffectedIDs: ids,
		})
		switch severity {
		case "critical":
			rep.Score -= 25
		case "high":
			rep.Score -= 15
		default:
			rep.Score -= 6
		}
	}

	inDeg := make(map[string]int, len(topo.Nodes))
	outEdges := make(map[string][]TopologyEdge, len(topo.Nodes))
	for _, e := range topo.Edges {
		if e.Source == e.Target {
			continue
		}
		outEdges[e.Source] = append(outEdges[e.Source], e)
		inDeg[e.Target]++
	}
	// Edges may use a group as an endpoint (aggregated cross-cutting links); its member nodes are connected.
	groupMembers := topologyGroupMembers(topo)
	viaGroup := make(map[string]bool)
	for _, e := range topo.Edges {
		for _, end := range []string{e.Source, e.Target} {
			for _, m := range groupMembers[end] {
				viaGroup[m] = true
			}
		}
	}

	if len(topo.Nodes) > 1 && kind != "wireframe" {
		for _, n := range topo.Nodes {
			if n.Shape == "note" {
				continue
			}
			if inDeg[n.ID] == 0 && len(outEdges[n.ID]) == 0 && !viaGroup[n.ID] {
				addIssue("DIAG_ORPHAN_NODE", "high",
					fmt.Sprintf("孤立节点 %q（%s）没有任何连线，请补充上下游边或移除冗余节点。", n.ID, n.Label),
					n.ID)
			}
		}
	}

	if kind == "flowchart" || kind == "swimlane" {
		hasStart := false
		hasEnd := false
		for _, n := range topo.Nodes {
			if n.Shape == "note" {
				continue
			}
			sh := canonicalCanvasShapeKind(n.Shape)
			outs := outEdges[n.ID]
			ins := inDeg[n.ID]

			if ins == 0 && len(outs) > 0 {
				hasStart = true
			}
			if len(outs) == 0 && ins > 0 && (sh == "stadium" || containsAnyKeywordCI(n.Label, flowEndKeywords)) {
				hasEnd = true
			}

			if sh == "diamond" {
				if len(outs) < 2 {
					addIssue("FLOW_DIAMOND_SINGLE_BRANCH", "critical",
						fmt.Sprintf("菱形判断节点 %q（%s）当前只有 %d 条出边；判断节点必须至少有 2 条条件分支（例如「是/通过」与「否/驳回」）。", n.ID, n.Label, len(outs)),
						n.ID)
				} else {
					unlabeled := 0
					for _, oe := range outs {
						if strings.TrimSpace(oe.Label) == "" {
							unlabeled++
						}
					}
					if unlabeled > 0 {
						addIssue("FLOW_DIAMOND_UNLABELED_EDGE", "high",
							fmt.Sprintf("菱形判断节点 %q（%s）有 %d 条分支连线缺少条件文字 label，请为每条分支标注「是/否」或具体条件。", n.ID, n.Label, unlabeled),
							n.ID)
					}
				}
			}

			if len(topo.Nodes) >= 3 && ins > 0 && len(outs) == 0 && sh != "stadium" && !containsAnyKeywordCI(n.Label, flowEndKeywords) {
				addIssue("FLOW_DEAD_END_STEP", "critical",
					fmt.Sprintf("流程步骤节点 %q（%s）没有后续出边，也不是胶囊结束节点(shape=\"stadium\")；请将其连向结束节点或回退重试节点。", n.ID, n.Label),
					n.ID)
			}
		}

		if len(topo.Nodes) >= 3 && !hasStart {
			addIssue("FLOW_MISSING_START", "medium",
				"流程图缺少明确的起点节点（建议使用 shape=\"stadium\" 的开始胶囊节点）。")
		}
		if len(topo.Nodes) >= 3 && !hasEnd {
			addIssue("FLOW_MISSING_END", "high",
				"流程图缺少明确的闭环终点（请添加 shape=\"stadium\" 的「流程结束」节点并汇合各终止分支）。")
		}

		if kind == "swimlane" {
			swimlaneGroups := 0
			for _, g := range topo.Groups {
				if g.Kind == "swimlane" || g.Kind == "" {
					swimlaneGroups++
				}
			}
			if swimlaneGroups < 2 {
				addIssue("SWIMLANE_MISSING_LANES", "high",
					"泳道图(swimlane)应至少定义 2 个 kind=\"swimlane\" 的角色/部门分组，并将每个节点的 groupId 归入对应泳道。")
			} else {
				for _, n := range topo.Nodes {
					if n.Shape != "note" && strings.TrimSpace(n.GroupID) == "" {
						addIssue("SWIMLANE_UNGROUPED_NODE", "high",
							fmt.Sprintf("泳道图节点 %q（%s）未指定 groupId，请将其归入对应角色/部门泳道。", n.ID, n.Label),
							n.ID)
					}
				}
			}
		}
	}

	if kind == "er" {
		for _, n := range topo.Nodes {
			if n.Shape == "er_entity" && len(n.ERFields) == 0 {
				addIssue("ER_EMPTY_FIELDS", "high",
					fmt.Sprintf("ER 数据表 %q（%s）缺少 erFields 字段定义，请补充主键(pk:true)、外键与核心业务列。", n.ID, n.Label),
					n.ID)
			}
		}
	}

	if compiled != nil && compiled.Scene != nil {
		rep.Overlaps = countSceneNodeOverlaps(compiled.Scene)
		if rep.Overlaps >= 2 {
			addIssue("LAYOUT_NODE_OVERLAP", "high",
				fmt.Sprintf("编译后检测到 %d 处图元边界重叠，请精简过密节点或拆分分组后重新排版。", rep.Overlaps))
		} else if rep.Overlaps == 1 {
			addIssue("LAYOUT_NODE_OVERLAP", "medium",
				"编译后检测到 1 处图元边界紧贴或重叠，建议精简跨层连线或优化分组分布。")
		}
		s.inspectConnectorReadability(&rep, topo, compiled, kind, addIssue)
		if kind == "architecture" && s.skills != nil {
			archAudit := s.skills.AuditArchitecture(compiled.Scene, false)
			for _, f := range archAudit.Findings {
				if f.RuleID == "ARCH_PUBLIC_DB" {
					// Advisory only: never block physical/network topologies (e.g. server room switches -> DB racks)
					addIssue(f.RuleID, "medium", f.Title+"："+f.Suggestion, f.AffectedIDs...)
				}
			}
		}
	}

	// Detail & visual polish checks: label conciseness, group density balance, and graph connectivity
	if len(topo.Nodes) >= 2 {
		var longLabelIDs []string
		groupCounts := make(map[string]int, len(topo.Groups))
		for _, n := range topo.Nodes {
			if n.GroupID != "" {
				groupCounts[n.GroupID]++
			}
			if n.Shape != "note" && len([]rune(strings.TrimSpace(n.Label))) > 20 {
				longLabelIDs = append(longLabelIDs, n.ID)
			}
		}
		if len(longLabelIDs) > 0 {
			addIssue("LAYOUT_LABEL_LONG", "medium",
				fmt.Sprintf("检测到 %d 个节点主标题偏长（超过 20 字），建议精简主标题并将技术规格移至 subLabel。", len(longLabelIDs)),
				longLabelIDs...)
		}
		for _, g := range topo.Groups {
			if groupCounts[g.ID] >= 9 {
				addIssue("LAYOUT_GROUP_OVERLOAD", "medium",
					fmt.Sprintf("分区「%s」包含 %d 个节点偏拥挤，建议拆分为更均衡的子分区以提升阅读层次。", g.Label, groupCounts[g.ID]),
					g.ID)
			}
		}
		if len(topo.Nodes) >= 4 && kind != "wireframe" && kind != "er" && kind != "uml" {
			if islands := countDisconnectedIslands(topo); islands > 1 {
				addIssue("DIAG_DISCONNECTED", "medium",
					fmt.Sprintf("画布存在 %d 个互不连通的孤立子图，请核对是否遗漏关键连接链路。", islands))
			}
		}
	}

	if rep.Score < 0 {
		rep.Score = 0
	}
	// Advisory (medium) findings add up: several of them also fail the gate so the agent tidies up.
	rep.Passed = rep.blockingIssueCount() == 0 && rep.Score >= qualityPassScore
	return rep
}

// qualityPassScore is the minimum self-check score; one medium finding (-6) still passes, two don't.
const qualityPassScore = 90

// topologyGroupMembers maps every group ID to the IDs of all nodes inside it, including nested groups.
func topologyGroupMembers(topo *SemanticTopologyV1) map[string][]string {
	if topo == nil || len(topo.Groups) == 0 {
		return nil
	}
	parent := make(map[string]string, len(topo.Groups))
	for _, g := range topo.Groups {
		parent[g.ID] = g.ParentGroupID
	}
	members := make(map[string][]string, len(topo.Groups))
	for _, n := range topo.Nodes {
		seen := 0
		for gid := n.GroupID; gid != "" && seen <= len(topo.Groups); gid = parent[gid] {
			members[gid] = append(members[gid], n.ID)
			seen++
		}
	}
	return members
}

// inspectConnectorReadability flags the defects that make a routed diagram look messy even when it is
// structurally valid: crossing connectors, connectors cutting through cards, overloaded hub nodes and
// edge-dense "spaghetti" graphs. Messages name concrete edges and concrete fixes so the agent can repair.
func (s *Service) inspectConnectorReadability(
	rep *DiagramQualityReport,
	topo *SemanticTopologyV1,
	compiled *CompiledResult,
	kind string,
	addIssue func(ruleID, severity, msg string, ids ...string),
) {
	if kind == "sequence" || kind == "mindmap" || kind == "wireframe" {
		return
	}
	logicalByCanvas := make(map[string]string, len(compiled.IDMap))
	for logical, canvasID := range compiled.IDMap {
		logicalByCanvas[canvasID] = logical
	}
	toLogical := func(canvasID string) string {
		if l, ok := logicalByCanvas[canvasID]; ok {
			return l
		}
		return canvasID
	}

	geo := inspectEdgeGeometry(compiled.Scene)
	rep.Crossings = geo.Crossings
	rep.EdgesThroughNodes = geo.EdgesThroughNodes
	rep.DegradedEdges = geo.DegradedEdges

	if geo.EdgesThroughNodes > 0 {
		desc, ids := describeEdges(geo.throughNodeEdges, 5, toLogical, topo)
		addIssue("LAYOUT_EDGE_THROUGH_NODE", "high",
			fmt.Sprintf("有 %d 条连线穿过了无关图元：%s。请删除非必要的跨层连线、把监控/日志/配置等横切能力收拢进一个备注节点（不连线），或调整 layerHint/groupId 让两端相邻。", geo.EdgesThroughNodes, desc),
			ids...)
	}
	crossLimit := max(2, rep.EdgeCount/5)
	if geo.Crossings > 0 {
		desc, ids := describeEdges(geo.worstEdges, 5, toLogical, topo)
		severity := "medium"
		if geo.Crossings > crossLimit {
			severity = "high"
		}
		addIssue("LAYOUT_EDGE_CROSSING", severity,
			fmt.Sprintf("连线存在 %d 处交叉（建议 ≤ %d）。交叉最多的连线：%s。请优先删除或合并这些连线（监控/日志/配置等横切能力收拢进一个备注节点、不连线），并检查 layerHint 是否单调沿主流向。", geo.Crossings, crossLimit, desc),
			ids...)
	}

	degree := make(map[string]int, len(topo.Nodes))
	for _, e := range topo.Edges {
		if e.Source == e.Target {
			continue
		}
		degree[e.Source]++
		degree[e.Target]++
	}
	hubLabel := make(map[string]string, len(topo.Nodes))
	for _, n := range topo.Nodes {
		hubLabel[n.ID] = n.Label
	}
	var hubs []string
	for _, n := range topo.Nodes {
		d := degree[n.ID]
		if d > rep.MaxNodeDegree {
			rep.MaxNodeDegree = d
		}
		if d >= 6 {
			hubs = append(hubs, n.ID)
		}
	}
	if len(hubs) > 0 && kind != "er" && kind != "uml" {
		sort.Slice(hubs, func(i, j int) bool { return degree[hubs[i]] > degree[hubs[j]] })
		var parts []string
		for _, id := range hubs {
			parts = append(parts, fmt.Sprintf("%s（%s，%d 条）", id, hubLabel[id], degree[id]))
		}
		severity := "medium"
		if degree[hubs[0]] >= 8 {
			severity = "high"
		}
		addIssue("LAYOUT_HUB_OVERLOAD", severity,
			fmt.Sprintf("节点连线过多形成“蜘蛛网”：%s。请把指向同一分组内多个节点的连线合并为一条连到该分组(group id)的连线，横切能力收拢进备注节点，或删除次要连线。", strings.Join(parts, "、")),
			hubs...)
	}

	if rep.NodeCount >= 6 && rep.EdgeCount > rep.NodeCount*3/2 && kind != "er" && kind != "uml" {
		addIssue("LAYOUT_EDGE_DENSE", "high",
			fmt.Sprintf("连线数量（%d 条）远多于节点数（%d 个），画面会非常杂乱。请只保留主链路与关键依赖（目标 ≤ %d 条），删除重复、回程与横切连线。", rep.EdgeCount, rep.NodeCount, rep.NodeCount*5/4),
		)
	}
}

func countSceneNodeOverlaps(doc *graph.SceneDocument) int {
	if doc == nil {
		return 0
	}
	type box struct {
		x, y, w, h float64
	}
	var boxes []box
	for _, el := range doc.Elements {
		if el == nil || el.IsDeleted || el.Type == "edge" || graph.IsContainerType(el.Type) {
			continue
		}
		if el.Metadata != nil && (el.Metadata["seqRole"] == "lifeline" || el.Metadata["seqRole"] == "activation") {
			continue
		}
		boxes = append(boxes, box{x: el.X, y: el.Y, w: el.Width, h: el.Height})
	}
	overlaps := 0
	for i := 0; i < len(boxes); i++ {
		for j := i + 1; j < len(boxes); j++ {
			a, b := boxes[i], boxes[j]
			if a.x < b.x+b.w-1 && a.x+a.w-1 > b.x && a.y < b.y+b.h-1 && a.y+a.h-1 > b.y {
				overlaps++
			}
		}
	}
	return overlaps
}

func countDisconnectedIslands(topo *SemanticTopologyV1) int {
	if topo == nil || len(topo.Nodes) == 0 {
		return 0
	}
	adj := make(map[string][]string, len(topo.Nodes))
	nodeSet := make(map[string]bool, len(topo.Nodes))
	for _, n := range topo.Nodes {
		if n.Shape == "note" {
			continue
		}
		nodeSet[n.ID] = true
	}
	groupMembers := topologyGroupMembers(topo)
	endpoints := func(id string) []string {
		if nodeSet[id] {
			return []string{id}
		}
		return groupMembers[id]
	}
	link := func(a, b string) {
		if a != b && nodeSet[a] && nodeSet[b] {
			adj[a] = append(adj[a], b)
			adj[b] = append(adj[b], a)
		}
	}
	for _, e := range topo.Edges {
		srcs, dsts := endpoints(e.Source), endpoints(e.Target)
		if len(srcs) == 0 || len(dsts) == 0 {
			continue
		}
		// A group endpoint connects all its members: chain them, then attach the other side.
		for _, set := range [][]string{srcs, dsts} {
			for i := 1; i < len(set); i++ {
				link(set[0], set[i])
			}
		}
		link(srcs[0], dsts[0])
	}
	visited := make(map[string]bool, len(nodeSet))
	islands := 0
	for id := range nodeSet {
		if visited[id] {
			continue
		}
		islands++
		queue := []string{id}
		visited[id] = true
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, nb := range adj[cur] {
				if !visited[nb] {
					visited[nb] = true
					queue = append(queue, nb)
				}
			}
		}
	}
	return islands
}

func sanitizeCanvasScreenshotDataURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 2*1024*1024 {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "data:image/png;base64,") ||
		strings.HasPrefix(lower, "data:image/jpeg;base64,") ||
		strings.HasPrefix(lower, "data:image/webp;base64,") {
		return s
	}
	return ""
}

func cloneSemanticTopology(src *SemanticTopologyV1) *SemanticTopologyV1 {
	if src == nil {
		return nil
	}
	raw, _ := json.Marshal(src)
	var cp SemanticTopologyV1
	_ = json.Unmarshal(raw, &cp)
	return &cp
}

func (s *Service) redactOutbound(ctx context.Context, text string, restoreMap *map[string]string, mu *sync.Mutex) string {
	if s.redactor == nil || text == "" {
		return text
	}
	redacted, rmap, err := s.redactor.Redact(ctx, text)
	if err != nil {
		return text
	}
	if len(rmap) > 0 && restoreMap != nil {
		if mu != nil {
			mu.Lock()
			*restoreMap = mergeRestoreMap(*restoreMap, rmap)
			mu.Unlock()
		} else {
			*restoreMap = mergeRestoreMap(*restoreMap, rmap)
		}
	}
	return redacted
}

func (s *Service) restoreInbound(text string, restoreMap *map[string]string, mu *sync.Mutex) string {
	if s.redactor == nil || text == "" || restoreMap == nil {
		return text
	}
	var snap map[string]string
	if mu != nil {
		mu.Lock()
		snap = *restoreMap
		mu.Unlock()
	} else {
		snap = *restoreMap
	}
	return s.redactor.Restore(text, snap)
}

// mergeIncrementalElements merges groups, nodes, and edges into workingTopo in-place (by ID upsert).
func mergeIncrementalElements(
	base *SemanticTopologyV1,
	inferredKind string,
	title string,
	diagramKind string,
	direction string,
	groups []TopologyGroup,
	nodes []TopologyNode,
	edges []TopologyEdge,
) *SemanticTopologyV1 {
	var next *SemanticTopologyV1
	if base != nil {
		next = cloneSemanticTopology(base)
	} else {
		dk := strings.TrimSpace(diagramKind)
		if !validDiagKinds[dk] {
			dk = inferredKind
		}
		if !validDiagKinds[dk] {
			dk = "architecture"
		}
		next = &SemanticTopologyV1{
			SchemaVersion: "1.0",
			DiagramKind:   dk,
			Title:         "AI 实时构建画布",
		}
	}
	if strings.TrimSpace(diagramKind) != "" && validDiagKinds[strings.TrimSpace(diagramKind)] {
		next.DiagramKind = strings.TrimSpace(diagramKind)
	}
	if strings.TrimSpace(title) != "" {
		next.Title = SanitizePlainText(title, 120)
	}
	if strings.TrimSpace(direction) != "" && validDirections[strings.ToUpper(strings.TrimSpace(direction))] {
		next.Direction = strings.ToUpper(strings.TrimSpace(direction))
	}

	// Upsert groups (lossless merge: preserve existing fields omitted in partial update)
	groupIdx := make(map[string]int, len(next.Groups))
	for i, g := range next.Groups {
		groupIdx[g.ID] = i
	}
	for _, g := range groups {
		if idx, exists := groupIdx[g.ID]; exists {
			prev := next.Groups[idx]
			if strings.TrimSpace(g.Label) == "" {
				g.Label = prev.Label
			}
			if strings.TrimSpace(g.Kind) == "" {
				g.Kind = prev.Kind
			}
			if strings.TrimSpace(g.ParentGroupID) == "" {
				g.ParentGroupID = prev.ParentGroupID
			}
			if strings.TrimSpace(g.Tone) == "" {
				g.Tone = prev.Tone
			}
			next.Groups[idx] = g
		} else {
			groupIdx[g.ID] = len(next.Groups)
			next.Groups = append(next.Groups, g)
		}
	}

	// Upsert nodes (lossless merge: preserve existing attributes when partially updating a node by ID)
	nodeIdx := make(map[string]int, len(next.Nodes))
	for i, n := range next.Nodes {
		nodeIdx[n.ID] = i
	}
	for _, n := range nodes {
		if idx, exists := nodeIdx[n.ID]; exists {
			prev := next.Nodes[idx]
			if strings.TrimSpace(n.Label) == "" {
				n.Label = prev.Label
			}
			if strings.TrimSpace(n.SubLabel) == "" {
				n.SubLabel = prev.SubLabel
			}
			if strings.TrimSpace(n.Shape) == "" {
				n.Shape = prev.Shape
			}
			if strings.TrimSpace(n.IconSemantic) == "" {
				n.IconSemantic = prev.IconSemantic
			}
			if strings.TrimSpace(n.GroupID) == "" {
				n.GroupID = prev.GroupID
			}
			if n.LayerHint == 0 && prev.LayerHint > 0 {
				n.LayerHint = prev.LayerHint
			}
			if strings.TrimSpace(n.RoleTag) == "" {
				n.RoleTag = prev.RoleTag
			}
			if strings.TrimSpace(n.ReplicaHint) == "" {
				n.ReplicaHint = prev.ReplicaHint
			}
			if strings.TrimSpace(n.Tone) == "" {
				n.Tone = prev.Tone
			}
			if len(n.ERFields) == 0 && len(prev.ERFields) > 0 {
				n.ERFields = prev.ERFields
			}
			if strings.TrimSpace(n.ComponentRef) == "" {
				n.ComponentRef = prev.ComponentRef
			}
			next.Nodes[idx] = n
		} else {
			nodeIdx[n.ID] = len(next.Nodes)
			next.Nodes = append(next.Nodes, n)
		}
	}

	// Upsert edges (lossless merge by ID, or deduplicate identical source->target if no ID collision)
	edgeIdx := make(map[string]int, len(next.Edges))
	for i, e := range next.Edges {
		edgeIdx[e.ID] = i
	}
	for _, e := range edges {
		if e.ID == "" {
			e.ID = fmt.Sprintf("e_%s_%s", e.Source, e.Target)
		}
		if idx, exists := edgeIdx[e.ID]; exists {
			prev := next.Edges[idx]
			if strings.TrimSpace(e.Source) == "" {
				e.Source = prev.Source
			}
			if strings.TrimSpace(e.Target) == "" {
				e.Target = prev.Target
			}
			if strings.TrimSpace(e.Label) == "" {
				e.Label = prev.Label
			}
			if strings.TrimSpace(e.Kind) == "" {
				e.Kind = prev.Kind
			}
			if strings.TrimSpace(e.Style) == "" {
				e.Style = prev.Style
			}
			next.Edges[idx] = e
		} else {
			edgeIdx[e.ID] = len(next.Edges)
			next.Edges = append(next.Edges, e)
		}
	}
	return next
}

// extractTopologyFromScene hydrates a coordinate-free SemanticTopologyV1 directly from an existing live
// SceneDocument so the unified ReAct agent can read, modify in place, add, or delete elements without
// ever stacking duplicate layers on top of existing elements.
func extractTopologyFromScene(doc *graph.SceneDocument) (*SemanticTopologyV1, map[string]string, map[string]bool) {
	if doc == nil || len(doc.Elements) == 0 {
		return nil, nil, nil
	}

	var groupElems []*graph.Element
	var nodeElems []*graph.Element
	var edgeElems []*graph.Element
	for _, el := range doc.Elements {
		if el == nil || el.IsDeleted || strings.TrimSpace(el.ID) == "" {
			continue
		}
		if isDecorationElement(el) {
			// Presentation frames, ink, stamps and review marks are not part of the diagram's topology.
			continue
		}
		switch el.Type {
		case "edge":
			edgeElems = append(edgeElems, el)
		case "group", "swimlane":
			groupElems = append(groupElems, el)
		default:
			nodeElems = append(nodeElems, el)
		}
	}
	if len(nodeElems) == 0 {
		return nil, nil, nil
	}

	propStr := func(el *graph.Element, key string) string {
		if el.Props != nil {
			if v, ok := el.Props[key].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		if el.Metadata != nil {
			if v, ok := el.Metadata[key].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	propFloat := func(el *graph.Element, key string) (float64, bool) {
		if el.Props == nil {
			return 0, false
		}
		switch v := el.Props[key].(type) {
		case float64:
			return v, true
		case int:
			return float64(v), true
		case int64:
			return float64(v), true
		}
		return 0, false
	}

	sort.Slice(groupElems, func(i, j int) bool {
		li, okI := propFloat(groupElems[i], "laneIndex")
		lj, okJ := propFloat(groupElems[j], "laneIndex")
		if okI && okJ && li != lj {
			return li < lj
		}
		if math.Abs(groupElems[i].Y-groupElems[j].Y) > 24 {
			return groupElems[i].Y < groupElems[j].Y
		}
		if math.Abs(groupElems[i].X-groupElems[j].X) > 24 {
			return groupElems[i].X < groupElems[j].X
		}
		return groupElems[i].ID < groupElems[j].ID
	})
	sort.Slice(nodeElems, func(i, j int) bool {
		oi, okI := propFloat(nodeElems[i], "orderHint")
		oj, okJ := propFloat(nodeElems[j], "orderHint")
		if okI && okJ && oi != oj {
			return oi < oj
		}
		if math.Abs(nodeElems[i].Y-nodeElems[j].Y) > 24 {
			return nodeElems[i].Y < nodeElems[j].Y
		}
		if math.Abs(nodeElems[i].X-nodeElems[j].X) > 24 {
			return nodeElems[i].X < nodeElems[j].X
		}
		return nodeElems[i].ID < nodeElems[j].ID
	})
	sort.Slice(edgeElems, func(i, j int) bool {
		return edgeElems[i].ID < edgeElems[j].ID
	})

	stableIDMap := make(map[string]string, len(groupElems)+len(nodeElems)+len(edgeElems))
	seenCanvasIDs := make(map[string]bool, len(groupElems)+len(nodeElems)+len(edgeElems))
	elmToLogical := make(map[string]string, len(groupElems)+len(nodeElems)+len(edgeElems))
	usedLogical := make(map[string]bool)

	registerID := func(elID, prefix string, idx int) string {
		logical := elID
		if !localIDRe.MatchString(logical) {
			logical = sanitizeAutoLocalID(elID, prefix, idx)
		}
		base := logical
		for suffix := 2; usedLogical[logical]; suffix++ {
			logical = fmt.Sprintf("%s_%d", base, suffix)
			if len(logical) > 40 {
				logical = fmt.Sprintf("%s_%d_%d", prefix, idx, suffix)
			}
		}
		usedLogical[logical] = true
		elmToLogical[elID] = logical
		stableIDMap[logical] = elID
		seenCanvasIDs[elID] = true
		return logical
	}

	for i, g := range groupElems {
		registerID(g.ID, "g", i)
	}
	for i, n := range nodeElems {
		registerID(n.ID, "n", i)
	}
	for i, e := range edgeElems {
		registerID(e.ID, "e", i)
	}

	groupLogicalSet := make(map[string]bool, len(groupElems))
	for _, g := range groupElems {
		groupLogicalSet[elmToLogical[g.ID]] = true
	}

	groups := make([]TopologyGroup, 0, len(groupElems))
	hasSwimlane := false
	for _, g := range groupElems {
		lid := elmToLogical[g.ID]
		kind := propStr(g, "groupKind")
		if g.Type == "swimlane" || kind == "swimlane" {
			kind = "swimlane"
			hasSwimlane = true
		} else if kind == "" {
			kind = "zone"
		}
		label := ""
		if g.Label != nil {
			label = SanitizePlainText(g.Label.Text, 80)
		}
		if label == "" {
			label = "分区"
		}
		parentGID := ""
		if p := elmToLogical[g.ParentID]; p != "" && groupLogicalSet[p] && p != lid {
			parentGID = p
		}
		tone := propStr(g, "tone")
		if !validTones[tone] {
			tone = "slate"
		}
		groups = append(groups, TopologyGroup{
			ID:            lid,
			Label:         label,
			Kind:          kind,
			ParentGroupID: parentGID,
			Tone:          tone,
		})
	}

	nodes := make([]TopologyNode, 0, len(nodeElems))
	nodeOrGroupLogical := make(map[string]bool, len(groupElems)+len(nodeElems))
	for lid := range groupLogicalSet {
		nodeOrGroupLogical[lid] = true
	}
	erCount := 0
	umlCount := 0
	flowControlCount := 0
	iconCount := 0

	for _, n := range nodeElems {
		lid := elmToLogical[n.ID]
		nodeOrGroupLogical[lid] = true

		label := ""
		subLabel := propStr(n, "subLabel")
		if n.Metadata != nil {
			if t, ok := n.Metadata["title"].(string); ok && strings.TrimSpace(t) != "" {
				label = SanitizePlainText(t, 80)
			}
		}
		if label == "" && n.Label != nil && strings.TrimSpace(n.Label.Text) != "" {
			lines := strings.Split(strings.TrimSpace(n.Label.Text), "\n")
			label = SanitizePlainText(lines[0], 80)
			if subLabel == "" && len(lines) > 1 {
				subLabel = SanitizePlainText(strings.Join(lines[1:], " · "), 80)
			}
		}
		if label == "" {
			label = "节点"
		}

		shape := propStr(n, "shape")
		if !validShapes[shape] {
			sk := strings.ToLower(propStr(n, "shapeKind"))
			switch {
			case n.Type == "er_table":
				shape = "er_entity"
			case n.Type == "uml_class":
				shape = "uml_class"
			case n.Type == "sticky":
				shape = "note"
			case sk == "diamond":
				shape = "diamond"
			case sk == "stadium" || sk == "pill":
				shape = "stadium"
			case sk == "cylinder" || sk == "database":
				shape = "cylinder"
			case sk == "hexagon":
				shape = "hexagon"
			case sk == "parallelogram":
				shape = "parallelogram"
			case sk == "ellipse" || sk == "circle":
				shape = "ellipse"
			case sk == "document":
				shape = "document"
			case sk == "cloud":
				shape = "cloud"
			default:
				shape = "rounded_rect"
			}
		}
		if shape == "er_entity" {
			erCount++
		}
		if shape == "uml_class" {
			umlCount++
		}
		if shape == "diamond" || shape == "stadium" || shape == "parallelogram" {
			flowControlCount++
		}

		iconSem := propStr(n, "iconSemantic")
		if iconSem != "" {
			iconCount++
		}
		groupID := ""
		if p := elmToLogical[n.ParentID]; p != "" && groupLogicalSet[p] {
			groupID = p
		}
		layerHint := 0
		if lh, ok := propFloat(n, "layerHint"); ok && lh >= 0 && lh <= 20 {
			layerHint = int(math.Round(lh))
		}
		roleTag := propStr(n, "roleTag")
		if !validRoleTags[roleTag] {
			roleTag = ""
		}
		replicaHint := propStr(n, "replicaHint")
		if !validReplicaHints[replicaHint] {
			replicaHint = ""
		}
		tone := propStr(n, "tone")
		if !validTones[tone] {
			tone = ""
		}

		var erFields []ERField
		if n.Props != nil {
			if rawCols, ok := n.Props["columns"].([]any); ok && len(rawCols) > 0 {
				for _, item := range rawCols {
					m, ok := item.(map[string]any)
					if !ok {
						continue
					}
					fname, _ := m["name"].(string)
					dtype, _ := m["dataType"].(string)
					if dtype == "" {
						dtype, _ = m["type"].(string)
					}
					if strings.TrimSpace(fname) == "" {
						continue
					}
					pk, _ := m["pk"].(bool)
					fk, _ := m["fk"].(bool)
					nullable, _ := m["nullable"].(bool)
					erFields = append(erFields, ERField{
						Name:     strings.TrimSpace(fname),
						DataType: strings.TrimSpace(dtype),
						PK:       pk,
						FK:       fk,
						Nullable: nullable,
					})
				}
			}
		}

		nodes = append(nodes, TopologyNode{
			ID:           lid,
			Label:        label,
			SubLabel:     subLabel,
			Shape:        shape,
			IconSemantic: iconSem,
			GroupID:      groupID,
			LayerHint:    layerHint,
			RoleTag:      roleTag,
			ReplicaHint:  replicaHint,
			Tone:         tone,
			ERFields:     erFields,
			ComponentRef: n.ComponentRef,
		})
	}

	edges := make([]TopologyEdge, 0, len(edgeElems))
	verticalEdges := 0
	horizontalEdges := 0
	for _, e := range edgeElems {
		srcElm := propStr(e, "sourceId")
		dstElm := propStr(e, "targetId")
		src := elmToLogical[srcElm]
		dst := elmToLogical[dstElm]
		if src == "" || dst == "" || !nodeOrGroupLogical[src] || !nodeOrGroupLogical[dst] {
			continue
		}
		if sEl, okS := doc.Elements[srcElm]; okS && sEl != nil {
			if dEl, okD := doc.Elements[dstElm]; okD && dEl != nil {
				dx := math.Abs((dEl.X + dEl.Width/2) - (sEl.X + sEl.Width/2))
				dy := math.Abs((dEl.Y + dEl.Height/2) - (sEl.Y + sEl.Height/2))
				if dy >= dx {
					verticalEdges++
				} else {
					horizontalEdges++
				}
			}
		}
		kind := propStr(e, "edgeKind")
		if kind == "" {
			kind = "sync"
		}
		style := strings.ToLower(strings.TrimSpace(e.Style.StrokeStyle))
		if style != "dashed" && style != "dotted" {
			style = "solid"
		}
		bidir := false
		if e.Props != nil {
			if b, ok := e.Props["bidirectional"].(bool); ok {
				bidir = b
			}
		}
		edges = append(edges, TopologyEdge{
			ID:            elmToLogical[e.ID],
			Source:        src,
			Target:        dst,
			Label:         SanitizePlainText(extractEdgeLabelText(e), 60),
			Kind:          kind,
			Style:         style,
			Bidirectional: bidir,
		})
	}

	kind := "architecture"
	switch {
	case hasSwimlane:
		kind = "swimlane"
	case erCount > 0 && erCount*2 >= len(nodes):
		kind = "er"
	case umlCount > 0 && umlCount*2 >= len(nodes):
		kind = "uml"
	case flowControlCount >= 2 && iconCount == 0:
		kind = "flowchart"
	}

	direction := "TB"
	if horizontalEdges > verticalEdges {
		direction = "LR"
	}
	title := SanitizePlainText(doc.Title, 120)
	if title == "" {
		title = "当前画布拓扑"
	}
	renderStyle := doc.RenderStyle
	if renderStyle != "sketch" {
		renderStyle = "formal"
	}

	return &SemanticTopologyV1{
		SchemaVersion: "1.0",
		DiagramKind:   kind,
		Title:         title,
		Direction:     direction,
		RenderStyle:   renderStyle,
		Groups:        groups,
		Nodes:         nodes,
		Edges:         edges,
	}, stableIDMap, seenCanvasIDs
}

func buildHydratedCanvasContextJSON(topo *SemanticTopologyV1, selectedIDs []string, stableIDMap map[string]string) string {
	if topo == nil {
		return "{}"
	}
	// Map selected canvas elm IDs back to logical IDs so the LLM can reference them directly
	elmToLogical := make(map[string]string, len(stableIDMap))
	for logical, elmID := range stableIDMap {
		elmToLogical[elmID] = logical
	}
	var selLogical []string
	seenSel := make(map[string]bool)
	for _, sid := range selectedIDs {
		sid = strings.TrimSpace(sid)
		if sid == "" {
			continue
		}
		lid := elmToLogical[sid]
		if lid == "" {
			lid = sid
		}
		if !seenSel[lid] {
			seenSel[lid] = true
			selLogical = append(selLogical, lid)
		}
	}
	payload := map[string]any{
		"title":       topo.Title,
		"diagramKind": topo.DiagramKind,
		"direction":   topo.Direction,
		"groups":      topo.Groups,
		"nodes":       topo.Nodes,
		"edges":       topo.Edges,
	}
	if len(selLogical) > 0 {
		payload["selectedIds"] = selLogical
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

// canSalvageReActDraft reports whether a failed agent run may still deliver its last valid draft.
func canSalvageReActDraft(ctx context.Context, runErr error) bool {
	return ctx.Err() == nil && !errors.Is(runErr, context.Canceled) && !isQuotaExceededAppErr(runErr)
}

func reactInterruptedWarning(runErr error) string {
	reason := "上游模型连接中断"
	var ae *platform.AppError
	if errors.As(runErr, &ae) && ae.Code == ErrCodeProviderTimeout {
		reason = "上游模型响应超时"
	}
	return reason + "，已保留最近一次通过校验的画布草稿"
}

func appendInterruptWarning(warnings []string, warning string) []string {
	if warning == "" {
		return warnings
	}
	return append(append(make([]string, 0, len(warnings)+1), warnings...), warning)
}

// agentTurn tracks the model call in flight. Tools are not told which call they belong to, so they
// read it here to tag the events they emit (the client groups process rows by it).
type agentTurn struct {
	n atomic.Int32
}

func (t *agentTurn) current() int { return int(t.n.Load()) }

// trackTurn wraps an event listener so turn_start events update the tracked turn.
func (t *agentTurn) trackTurn(next reactagent.EventListener) reactagent.EventListener {
	return func(ev reactagent.Event) {
		if ev.Type == reactagent.EventTurnStart {
			t.n.Store(int32(ev.Turn))
		}
		next(ev)
	}
}

var streamingLabelRe = regexp.MustCompile(`"(?:stepLabel|label|title|name|script)"\s*:\s*"([^"\\]{1,48})"`)

type toolStreamTracker struct {
	mu       sync.Mutex
	bufByID  map[string]*strings.Builder
	lastEmit map[string]time.Time
}

func newToolStreamTracker() *toolStreamTracker {
	return &toolStreamTracker{
		bufByID:  make(map[string]*strings.Builder),
		lastEmit: make(map[string]time.Time),
	}
}

func (tr *toolStreamTracker) appendAndSummarize(callID, delta string) (summary string, shouldEmit bool) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	key := callID
	if key == "" {
		key = "_default"
	}
	b, ok := tr.bufByID[key]
	if !ok {
		b = &strings.Builder{}
		tr.bufByID[key] = b
	}
	if b.Len() < 32768 {
		b.WriteString(delta)
	}
	now := time.Now()
	if last, exists := tr.lastEmit[key]; exists && now.Sub(last) < 160*time.Millisecond {
		return "", false
	}
	matches := streamingLabelRe.FindAllStringSubmatch(b.String(), -1)
	if len(matches) == 0 {
		return "", false
	}
	var seen []string
	dedup := make(map[string]bool)
	for i := len(matches) - 1; i >= 0 && len(seen) < 4; i-- {
		val := strings.TrimSpace(matches[i][1])
		if val == "" || val == "1.0" || dedup[val] {
			continue
		}
		dedup[val] = true
		seen = append([]string{val}, seen...)
	}
	if len(seen) == 0 {
		return "", false
	}
	tr.lastEmit[key] = now
	return strings.Join(seen, " · "), true
}

func (tr *toolStreamTracker) clear(callID string) {
	tr.mu.Lock()
	delete(tr.bufByID, callID)
	delete(tr.lastEmit, callID)
	tr.mu.Unlock()
}

func (s *Service) buildReActHistory(
	ctx context.Context,
	history []ChatMessage,
	maxTurns int,
	restoreMap map[string]string,
) ([]reactagent.Message, map[string]string, error) {
	sanitized := appendSanitizedChatHistory(nil, history, maxTurns)
	out := make([]reactagent.Message, 0, len(sanitized))
	for _, m := range sanitized {
		redacted, rmap, err := s.redactor.Redact(ctx, m.Content)
		if err != nil {
			return out, restoreMap, err
		}
		restoreMap = mergeRestoreMap(restoreMap, rmap)
		role := reactagent.RoleUser
		if m.Role == "assistant" {
			role = reactagent.RoleAssistant
		}
		out = append(out, reactagent.Message{
			Role:    role,
			Content: redacted,
		})
	}
	return out, restoreMap, nil
}
