package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/reactagent"
)

// Agent tools: skill access, script execution and the canvas primitives. Tools report facts (the
// diagram, measured layout quality); deciding what to do with them is up to the agent and its skills.

// canvasOp is one canvas primitive shared by the tools and the script API. args are the model's
// (redacted) JSON arguments; the result is JSON in the model's redacted view.
type canvasOp func(ctx context.Context, callID string, args json.RawMessage) (string, error)

type canvasToolDef struct {
	name, description string
	params            map[string]any
	op                canvasOp
}

func (r *canvasAgentRun) canvasTools() []canvasToolDef {
	return []canvasToolDef{
		{"canvas_read", "Read the current diagram on the canvas (coordinate-free groups, nodes, edges, selectedIds, stats).",
			objectSchema(nil), r.opRead},
		{"canvas_draw", "Add or change groups, nodes and edges, then re-layout and render the whole diagram. Elements are merged by id: a known id updates that element (omitted fields keep their value), a new id adds one. replace=true discards the current diagram first. Returns the layout report measured on the rendered canvas.",
			canvasDrawSchema(), r.opDraw},
		{"canvas_remove", "Remove groups, nodes or edges by id and re-layout. Members of a removed group stay ungrouped; edges of removed nodes are dropped. Returns the layout report.",
			objectSchema(map[string]any{"ids": stringArraySchema("Ids to remove")}, "ids"), r.opRemove},
		{"canvas_import", "Parse Mermaid (flowchart/sequence/er/class/state) or SQL CREATE TABLE DDL into a grouped diagram and render it, replacing the current diagram. Returns the layout report.",
			objectSchema(map[string]any{
				"source": map[string]any{"type": "string", "description": "Mermaid source or SQL DDL"},
				"title":  map[string]any{"type": "string"},
			}, "source"), r.opImport},
		{"canvas_check", "Measure the current canvas without changing it: quality score, crossings, lines through cards, overlaps and issues with the ids involved.",
			objectSchema(nil), r.opCheck},
		{"canvas_annotate", "Mark up the diagram like a reviewer with a pen: circle, underline, highlight (highlighter), strike (cross out), check (tick), note (sticky note with an arrow to its targets), text (handwritten-style remark above the targets) and stamp (emoji). Marks are anchored to element ids and follow them when the layout changes; they never change the diagram itself. Returns the mark ids.",
			canvasAnnotateSchema(), r.opAnnotate},
		{"canvas_erase", "Eraser: remove marks by mark id, all marks on given targets, or all marks (all=true). Ink, stamps and marks that were already on the canvas before this run (listed by canvas_read as userInk) are erased only when named in ids or with all=true and includeUserInk=true.",
			objectSchema(map[string]any{
				"ids":            stringArraySchema("Mark ids or user ink ids"),
				"targets":        stringArraySchema("Erase marks attached to these element ids"),
				"all":            map[string]any{"type": "boolean"},
				"includeUserInk": map[string]any{"type": "boolean"},
			}), r.opErase},
		{"canvas_audit", "Review the architecture on the canvas: single points of failure, missing security/auth, cycles and similar findings with affected ids and suggestions.",
			objectSchema(nil), r.opAudit},
	}
}

func (r *canvasAgentRun) buildTools() []reactagent.ToolSpec {
	var tools []reactagent.ToolSpec
	ops := r.canvasTools()
	for _, def := range ops {
		op := def.op
		tools = append(tools, reactagent.ToolSpec{
			Name:          def.name,
			Description:   def.description,
			Parameters:    def.params,
			ExecutionMode: reactagent.ModeSequential,
			Execute: func(ctx context.Context, call reactagent.ToolCall, _ reactagent.ToolUpdateEmitter) (reactagent.ToolResult, error) {
				out, err := op(ctx, call.ID, call.Arguments)
				if err != nil {
					return reactagent.ToolResult{Content: err.Error(), IsError: true}, nil
				}
				return reactagent.ToolResult{Content: out}, nil
			},
		})
	}

	tools = append(tools, reactagent.ToolSpec{
		Name:        "read_skill",
		Description: "Load a skill's instructions (SKILL.md) or one of its files (references/..., scripts/...). Load the skills that match the task before working on it.",
		Parameters: objectSchema(map[string]any{
			"name": map[string]any{"type": "string", "description": "Skill name from <available_skills>"},
			"file": map[string]any{"type": "string", "description": "File relative to the skill directory; default SKILL.md"},
		}, "name"),
		ExecutionMode: reactagent.ModeSequential,
		Execute: func(_ context.Context, call reactagent.ToolCall, _ reactagent.ToolUpdateEmitter) (reactagent.ToolResult, error) {
			var args struct{ Name, File string }
			if err := reactagent.ParseToolArgs(call.Arguments, &args); err != nil {
				return reactagent.ToolResult{Content: err.Error(), IsError: true}, nil
			}
			body, sk, err := readAgentSkillFile(args.Name, args.File)
			if err != nil {
				return reactagent.ToolResult{Content: err.Error(), IsError: true}, nil
			}
			if len(sk.Files) > 1 {
				body += "\n\n---\nFiles of skill " + sk.Name + ": " + strings.Join(sk.Files, ", ")
			}
			return reactagent.ToolResult{Content: body}, nil
		},
	})

	if r.viewCanvas {
		tools = append(tools, r.canvasViewTool())
	}

	tools = append(tools, reactagent.ToolSpec{
		Name: "run_script",
		Description: "Run JavaScript against the canvas: a skill script (skill + script) or inline code. " +
			"Globals: canvas.read(), canvas.draw({...}), canvas.remove({ids}), canvas.import({source}), canvas.check(), canvas.audit() " +
			"(synchronous, same arguments and results as the canvas_* tools, as objects), args, console.log. " +
			"Top-level `return value` hands the value back. No async/await, require, timers, network or files; 5 s and 40 canvas calls max.",
		Parameters: objectSchema(map[string]any{
			"skill":  map[string]any{"type": "string", "description": "Skill that ships the script"},
			"script": map[string]any{"type": "string", "description": "Script path inside the skill, e.g. scripts/crossings.js"},
			"code":   map[string]any{"type": "string", "description": "Inline JavaScript (instead of skill + script)"},
			"args":   map[string]any{"type": "object", "description": "Value exposed to the script as `args`"},
		}),
		ExecutionMode: reactagent.ModeSequential,
		Execute: func(ctx context.Context, call reactagent.ToolCall, _ reactagent.ToolUpdateEmitter) (reactagent.ToolResult, error) {
			var args struct {
				Skill, Script, Code string
				Args                json.RawMessage
			}
			if err := reactagent.ParseToolArgs(call.Arguments, &args); err != nil {
				return reactagent.ToolResult{Content: err.Error(), IsError: true}, nil
			}
			src := args.Code
			if strings.TrimSpace(args.Script) != "" {
				if !strings.HasPrefix(strings.TrimPrefix(args.Script, "./"), "scripts/") {
					return reactagent.ToolResult{Content: "script must be a file under the skill's scripts/ directory", IsError: true}, nil
				}
				body, _, err := readAgentSkillFile(args.Skill, args.Script)
				if err != nil {
					return reactagent.ToolResult{Content: err.Error(), IsError: true}, nil
				}
				src = body
			}
			if strings.TrimSpace(src) == "" {
				return reactagent.ToolResult{Content: "run_script needs skill + script or code", IsError: true}, nil
			}
			host := make(map[string]scriptHostFunc, len(ops))
			for _, def := range ops {
				op := def.op
				host[strings.TrimPrefix(def.name, "canvas_")] = func(hctx context.Context, raw json.RawMessage) (any, error) {
					out, err := op(hctx, call.ID, raw)
					if err != nil {
						return nil, err
					}
					var v any
					if err := json.Unmarshal([]byte(out), &v); err != nil {
						return out, nil
					}
					return v, nil
				}
			}
			res, err := runAgentScript(ctx, src, args.Args, host, scriptRunOptions{})
			if err != nil {
				return reactagent.ToolResult{Content: "script failed: " + err.Error(), IsError: true}, nil
			}
			out, _ := json.Marshal(res)
			return reactagent.ToolResult{Content: string(out)}, nil
		},
	})
	return tools
}

// ---------------------------------------------------------------------------------------------
// Canvas operations
// ---------------------------------------------------------------------------------------------

func (r *canvasAgentRun) opRead(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
	r.mu.Lock()
	topo := cloneSemanticTopology(r.topology)
	idMap := cloneStringMap(r.stableIDMap)
	r.mu.Unlock()
	if topo == nil {
		return `{"stats":{"nodes":0,"edges":0,"groups":0},"note":"the canvas is empty"}`, nil
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(buildHydratedCanvasContextJSON(topo, r.selectedIDs, idMap)), &payload)
	payload["stats"] = map[string]int{"nodes": len(topo.Nodes), "edges": len(topo.Edges), "groups": len(topo.Groups)}
	r.mu.Lock()
	marks, ink := r.markupSummaryLocked()
	r.mu.Unlock()
	if len(marks) > 0 {
		payload["marks"] = marks
	}
	if len(ink) > 0 {
		payload["userInk"] = ink
	}
	return r.outbound(ctx, payload)
}

func (r *canvasAgentRun) opDraw(ctx context.Context, callID string, raw json.RawMessage) (string, error) {
	if _, _, err := ScanForbiddenCoordKeys(raw); err != nil {
		return "", fmt.Errorf("coordinates are not allowed (the layout engine places everything): %s", r.redact(ctx, err.Error()))
	}
	var args struct {
		StepLabel   string          `json:"stepLabel"`
		Replace     bool            `json:"replace"`
		DiagramKind string          `json:"diagramKind"`
		Title       string          `json:"title"`
		Direction   string          `json:"direction"`
		Groups      []TopologyGroup `json:"groups"`
		Nodes       []TopologyNode  `json:"nodes"`
		Edges       []TopologyEdge  `json:"edges"`
	}
	if err := reactagent.ParseToolArgs(raw, &args); err != nil {
		return "", fmt.Errorf("invalid arguments: %s", r.redact(ctx, err.Error()))
	}
	if len(args.Groups)+len(args.Nodes)+len(args.Edges) == 0 && args.Title == "" && args.Direction == "" && args.DiagramKind == "" {
		return "", fmt.Errorf("canvas_draw got nothing to draw: pass groups, nodes or edges")
	}
	base := r.redactedTopology(ctx)
	if args.Replace {
		base = nil
	}
	merged := mergeIncrementalElements(base, r.diagramKind, args.Title, args.DiagramKind, args.Direction, args.Groups, args.Nodes, args.Edges)
	if len(merged.Nodes) == 0 {
		return "", fmt.Errorf("the diagram needs at least one node")
	}
	return r.commitTopology(ctx, callID, "canvas_draw", args.StepLabel, merged, args.Replace)
}

func (r *canvasAgentRun) opRemove(ctx context.Context, callID string, raw json.RawMessage) (string, error) {
	var args struct {
		IDs []string `json:"ids"`
	}
	if err := reactagent.ParseToolArgs(raw, &args); err != nil || len(args.IDs) == 0 {
		return "", fmt.Errorf("canvas_remove needs a non-empty ids array")
	}
	cur := r.redactedTopology(ctx)
	if cur == nil {
		return "", fmt.Errorf("the canvas is empty")
	}
	rem := make(map[string]bool, len(args.IDs))
	for _, id := range args.IDs {
		rem[strings.TrimSpace(id)] = true
	}
	kept := make(map[string]bool)
	var groups []TopologyGroup
	for _, g := range cur.Groups {
		if rem[g.ID] {
			continue
		}
		if rem[g.ParentGroupID] {
			g.ParentGroupID = ""
		}
		groups = append(groups, g)
		kept[g.ID] = true
	}
	var nodes []TopologyNode
	for _, n := range cur.Nodes {
		if rem[n.ID] {
			continue
		}
		if rem[n.GroupID] {
			n.GroupID = ""
		}
		nodes = append(nodes, n)
		kept[n.ID] = true
	}
	var edges []TopologyEdge
	for _, e := range cur.Edges {
		if !rem[e.ID] && kept[e.Source] && kept[e.Target] {
			edges = append(edges, e)
		}
	}
	if len(nodes) == 0 {
		return "", fmt.Errorf("removing these ids would leave no node; use canvas_draw with replace=true to start over")
	}
	cur.Groups, cur.Nodes, cur.Edges = groups, nodes, edges
	return r.commitTopology(ctx, callID, "canvas_remove", fmt.Sprintf("删除 %d 个元素", len(rem)), cur, false)
}

func (r *canvasAgentRun) opImport(ctx context.Context, callID string, raw json.RawMessage) (string, error) {
	var args struct{ Source, Title string }
	if err := reactagent.ParseToolArgs(raw, &args); err != nil || strings.TrimSpace(args.Source) == "" {
		return "", fmt.Errorf("canvas_import needs a non-empty source")
	}
	title := r.restore(args.Title)
	if r.forcedTitle != "" {
		title = r.forcedTitle
	}
	enh, err := r.s.skills.EnhanceDDLOrMermaid(ctx, EnhanceRequest{Source: r.restore(args.Source), Format: "auto", Title: title})
	if err != nil {
		return "", fmt.Errorf("could not parse the source: %s", r.redact(ctx, err.Error()))
	}
	redTopo, err := r.redactTopology(ctx, enh.Topology)
	if err != nil {
		return "", err
	}
	return r.commitTopology(ctx, callID, "canvas_import", "导入 Mermaid / DDL", redTopo, true)
}

func (r *canvasAgentRun) opCheck(ctx context.Context, callID string, _ json.RawMessage) (string, error) {
	r.mu.Lock()
	if r.topology == nil {
		r.mu.Unlock()
		return "", fmt.Errorf("the canvas is empty")
	}
	q := r.quality
	r.checkedLatest = true
	r.mu.Unlock()
	r.emitQualityCheck(callID, "canvas_check", q)
	return r.outbound(ctx, map[string]any{
		"quality": qualityFacts(q),
		"totals":  map[string]int{"nodes": q.NodeCount, "edges": q.EdgeCount, "groups": q.GroupCount},
	})
}

func (r *canvasAgentRun) opAudit(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
	r.mu.Lock()
	scene := r.diagramScene()
	logicalOf := invertStringMap(r.stableIDMap)
	r.mu.Unlock()
	if scene == nil {
		return "", fmt.Errorf("the canvas is empty")
	}
	rep := r.s.skills.AuditArchitecture(scene, false)
	findings := make([]map[string]any, 0, len(rep.Findings))
	for _, f := range rep.Findings {
		ids := make([]string, 0, len(f.AffectedIDs))
		for _, id := range f.AffectedIDs {
			if l := logicalOf[id]; l != "" {
				id = l
			}
			ids = append(ids, id)
		}
		findings = append(findings, map[string]any{
			"ruleId": f.RuleID, "severity": f.Severity, "title": f.Title,
			"description": f.Description, "affectedIds": ids, "suggestion": f.Suggestion,
		})
	}
	return r.outbound(ctx, map[string]any{"score": rep.Score, "summary": rep.Summary, "findings": findings})
}

// ---------------------------------------------------------------------------------------------
// Schemas
// ---------------------------------------------------------------------------------------------

func objectSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func stringArraySchema(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

func enumString(values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values}
}

func canvasDrawSchema() map[string]any {
	str := map[string]any{"type": "string"}
	return objectSchema(map[string]any{
		"stepLabel":   map[string]any{"type": "string", "description": "Short Chinese label of what this call draws, shown to the user"},
		"replace":     map[string]any{"type": "boolean", "description": "Discard the current diagram first (only for a brand-new diagram)"},
		"diagramKind": enumString("architecture", "flowchart", "sequence", "er", "swimlane", "wireframe", "mindmap", "uml"),
		"title":       str,
		"direction":   enumString("TB", "LR", "BT", "RL"),
		"groups": map[string]any{"type": "array", "items": objectSchema(map[string]any{
			"id": str, "label": str, "parentGroupId": str, "tone": str,
			"kind": enumString("zone", "vpc", "cluster", "swimlane", "boundary"),
		}, "id")},
		"nodes": map[string]any{"type": "array", "items": objectSchema(map[string]any{
			"id": str, "label": str, "subLabel": str, "iconSemantic": str, "groupId": str,
			"layerHint": map[string]any{"type": "integer"}, "roleTag": str, "replicaHint": str, "tone": str,
			"shape": enumString("rounded_rect", "rectangle", "stadium", "diamond", "parallelogram", "cylinder", "hexagon",
				"ellipse", "document", "cloud", "note", "er_entity", "uml_class", "wireframe_card", "wireframe_table"),
			"erFields": map[string]any{"type": "array", "items": objectSchema(map[string]any{
				"name": str, "dataType": str, "pk": map[string]any{"type": "boolean"}, "fk": map[string]any{"type": "boolean"},
			}, "name", "dataType")},
		}, "id")},
		"edges": map[string]any{"type": "array", "items": objectSchema(map[string]any{
			"id": str, "source": str, "target": str, "label": str,
			"kind":          enumString("sync", "async", "data", "dependency", "inheritance", "er_1_n", "er_1_1", "er_n_m"),
			"style":         enumString("solid", "dashed", "dotted"),
			"bidirectional": map[string]any{"type": "boolean"},
		}, "id")},
	})
}

func cloneStringMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func invertStringMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[v] = k
	}
	return out
}
