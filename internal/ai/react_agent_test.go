package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dop251/goja"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// agentLLMRequest is the part of an OpenAI chat request the scripted mock looks at.
type agentLLMRequest struct {
	ToolChoice any `json:"tool_choice"`
	Messages   []struct {
		Role       string `json:"role"`
		Content    any    `json:"content"`
		ToolCallID string `json:"tool_call_id"`
	} `json:"messages"`
	Tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
	raw string
}

func (r agentLLMRequest) lastContent() string {
	if len(r.Messages) == 0 {
		return ""
	}
	return fmt.Sprint(r.Messages[len(r.Messages)-1].Content)
}

func (r agentLLMRequest) toolResults() []string {
	var out []string
	for _, m := range r.Messages {
		if m.Role == "tool" {
			out = append(out, fmt.Sprint(m.Content))
		}
	}
	return out
}

func agentToolCall(id, name string, args any) map[string]any {
	raw, _ := json.Marshal(args)
	return map[string]any{
		"choices": []map[string]any{{"message": map[string]any{"tool_calls": []map[string]any{{
			"id": id, "type": "function", "function": map[string]any{"name": name, "arguments": string(raw)},
		}}}}},
		"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 50},
	}
}

func agentText(text string) map[string]any {
	return map[string]any{
		"choices": []map[string]any{{"message": map[string]any{"content": text}}},
		"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": 50},
	}
}

// newScriptedAgentService serves one scripted response per model call (the last one repeats) and
// returns a Service wired to it plus the recorded requests.
func newScriptedAgentService(t *testing.T, model string, turns ...func(req agentLLMRequest) map[string]any) (*Service, *[]agentLLMRequest) {
	t.Helper()
	var (
		mu   sync.Mutex
		reqs []agentLLMRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agentLLMRequest
		raw := new(strings.Builder)
		dec := json.NewDecoder(r.Body)
		var anyBody json.RawMessage
		_ = dec.Decode(&anyBody)
		raw.Write(anyBody)
		_ = json.Unmarshal(anyBody, &req)
		req.raw = raw.String()
		mu.Lock()
		reqs = append(reqs, req)
		n := len(reqs)
		mu.Unlock()
		out := turns[min(n, len(turns))-1](req)
		w.Header().Set("Content-Type", "application/json")
		if _, isErr := out["error"]; isErr {
			w.WriteHeader(http.StatusBadRequest)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	vault := &staticProviderVault{
		memKeyVault: *newMemKeyVault(),
		provider: &ProviderSecret{
			KeyID: "key_agent", TenantID: "tnt_agent", Name: "MockAgent", ProviderType: "openai_compat",
			BaseURL: srv.URL, Model: model, APIKey: "sk-agent", Managed: true, TimeoutSec: 30,
		},
	}
	svc, err := NewService(ServiceConfig{KeyVault: vault, TrustedGatewayURLs: []string{srv.URL}, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	return svc, &reqs
}

func agentCtx() context.Context {
	return platform.WithRequestContext(context.Background(), platform.RequestContext{TenantID: "tnt_agent", ActorID: "usr_agent", ActorKind: "user"})
}

// The agent decides its own steps: a flawed draft is reported (not blocked), the agent repairs it,
// checks, and finishes with prose. No finalize tool, no forced repair rounds.
func TestCanvasAgent_DrawReportRepairCheckFinish(t *testing.T) {
	flawed := map[string]any{
		"stepLabel": "报销主流程", "diagramKind": "flowchart", "title": "企业费用报销审批流程", "direction": "TB",
		"nodes": []map[string]any{
			{"id": "n_start", "label": "发起报销申请", "shape": "stadium"},
			{"id": "n_submit", "label": "提交报销单", "shape": "rounded_rect", "iconSemantic": "biz.order"},
			{"id": "n_audit", "label": "审核是否通过？", "shape": "diamond"},
			{"id": "n_pay", "label": "财务出纳打款", "shape": "rounded_rect"},
			{"id": "n_reject", "label": "退回补充票据", "shape": "rounded_rect"},
			{"id": "n_end", "label": "报销归档结束", "shape": "stadium"},
		},
		"edges": []map[string]any{
			{"id": "e1", "source": "n_start", "target": "n_submit"},
			{"id": "e2", "source": "n_submit", "target": "n_audit"},
			{"id": "e3", "source": "n_audit", "target": "n_pay"},
			{"id": "e4", "source": "n_pay", "target": "n_end"},
		},
	}
	repair := map[string]any{
		"stepLabel": "补全驳回分支",
		"edges": []map[string]any{
			{"id": "e3", "label": "通过"},
			{"id": "e5", "source": "n_audit", "target": "n_reject", "label": "驳回", "style": "dashed"},
			{"id": "e6", "source": "n_reject", "target": "n_submit", "label": "重新提交", "style": "dashed"},
		},
	}
	svc, reqs := newScriptedAgentService(t, "deepseek-chat",
		func(agentLLMRequest) map[string]any { return agentToolCall("c1", "canvas_draw", flawed) },
		func(agentLLMRequest) map[string]any { return agentToolCall("c2", "canvas_draw", repair) },
		func(agentLLMRequest) map[string]any { return agentToolCall("c3", "canvas_check", map[string]any{}) },
		func(agentLLMRequest) map[string]any {
			return agentText("已画好报销审批流程，含驳回重提闭环。")
		},
	)
	var verifies []map[string]any
	res, err := svc.Generate(agentCtx(), GenerateRequest{Prompt: "画企业费用报销审批流程图", Mode: "llm"}, func(ev string, p any) {
		if m, ok := p.(map[string]any); ok && ev == "ai.step" && m["stage"] == "react_verify" {
			verifies = append(verifies, m)
		}
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if len(*reqs) != 4 || res.Summary != "已画好报销审批流程，含驳回重提闭环。" || res.NoCanvasMutation {
		t.Fatalf("expected draw -> draw -> check -> reply, got %d calls, summary=%q", len(*reqs), res.Summary)
	}
	firstObs := (*reqs)[1].toolResults()[0]
	if !strings.Contains(firstObs, "FLOW_DIAMOND_SINGLE_BRANCH") || !strings.Contains(firstObs, `"passed":false`) {
		t.Fatalf("the layout report must state the defect as a fact, got %s", firstObs)
	}
	// The explicit check is the only self-check row: the final canvas was measured after its last change.
	if len(verifies) != 1 || verifies[0]["toolCallId"] != "c3" || verifies[0]["passed"] != true {
		t.Fatalf("expected one passed self-check row for canvas_check c3, got %+v", verifies)
	}
	if res.Usage == nil || res.Usage.TotalTokens != 600 {
		t.Fatalf("expected usage of 4 calls (600), got %+v", res.Usage)
	}

	byLabel := map[string]*graph.Element{}
	for _, el := range res.Scene.Elements {
		if el != nil && el.Type != "edge" && el.Label != nil {
			byLabel[el.Label.Text] = el
		}
	}
	start, submit, audit, pay, end := byLabel["发起报销申请"], byLabel["提交报销单"], byLabel["审核是否通过？"], byLabel["财务出纳打款"], byLabel["报销归档结束"]
	if start == nil || submit == nil || audit == nil || pay == nil || end == nil || audit.Type != "shape" {
		t.Fatalf("missing flowchart elements: %v", byLabel)
	}
	if !(start.Y < submit.Y && submit.Y < audit.Y && audit.Y < pay.Y && pay.Y < end.Y) {
		t.Fatalf("TB rank order broken by the loop-back edge: %.0f %.0f %.0f %.0f %.0f", start.Y, submit.Y, audit.Y, pay.Y, end.Y)
	}
	sides := map[string]bool{}
	for _, el := range res.Scene.Elements {
		if el == nil || el.Type != "edge" || el.Props["sourceId"] != audit.ID {
			continue
		}
		raw, _ := json.Marshal(el.Props["sourcePort"])
		var port struct {
			Side   string  `json:"side"`
			Offset float64 `json:"offset"`
		}
		if json.Unmarshal(raw, &port) != nil || port.Side == "" || math.Abs(port.Offset-0.5) > 0.01 {
			t.Fatalf("diamond branch %s must leave from a vertex, got %+v", el.ID, el.Props["sourcePort"])
		}
		sides[port.Side] = true
	}
	if len(sides) < 2 {
		t.Fatalf("diamond branches must use >= 2 vertices, got %v", sides)
	}
	if overlaps := countNodeOverlaps(res.Scene); overlaps != 0 {
		t.Fatalf("expected 0 overlaps, got %d", overlaps)
	}
}

// Draws merge by id across calls, keep element ids stable, and a run that ends without measuring
// its last change still shows the user one final self-check.
func TestCanvasAgent_StableIDsAndFinalCheck(t *testing.T) {
	svc, _ := newScriptedAgentService(t, "deepseek-chat",
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c1", "canvas_draw", map[string]any{
				"diagramKind": "architecture", "title": "订单系统",
				"nodes": []map[string]any{{"id": "web", "label": "Web 前端"}, {"id": "api", "label": "订单服务"}},
				"edges": []map[string]any{{"id": "e1", "source": "web", "target": "api"}},
			})
		},
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c2", "canvas_draw", map[string]any{
				"nodes": []map[string]any{{"id": "db", "label": "订单库", "shape": "cylinder"}},
				"edges": []map[string]any{{"id": "e2", "source": "api", "target": "db"}},
			})
		},
		func(agentLLMRequest) map[string]any { return agentText("完成。") },
	)
	var steps []map[string]any
	var finalChecks int
	res, err := svc.Generate(agentCtx(), GenerateRequest{Prompt: "画订单系统", Mode: "llm"}, func(ev string, p any) {
		m, _ := p.(map[string]any)
		switch {
		case ev == "ai.canvas_step":
			steps = append(steps, m)
		case ev == "ai.step" && m["stage"] == "react_verify" && m["tool"] == "final_check":
			finalChecks++
		}
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if len(steps) != 2 || finalChecks != 1 {
		t.Fatalf("expected 2 canvas steps and 1 final check, got %d / %d", len(steps), finalChecks)
	}
	idOf := func(sc *graph.SceneDocument, label string) string {
		for id, el := range sc.Elements {
			if el != nil && el.Label != nil && el.Label.Text == label {
				return id
			}
		}
		return ""
	}
	first, last := steps[0]["scene"].(*graph.SceneDocument), steps[1]["scene"].(*graph.SceneDocument)
	if id := idOf(first, "订单服务"); id == "" || id != idOf(last, "订单服务") {
		t.Fatalf("element ids must stay stable across draws")
	}
	if added, _ := steps[1]["addedElementIds"].([]string); len(added) != 2 {
		t.Fatalf("second draw adds the store and its edge only, got %v", added)
	}
	if len(res.Topology.Nodes) != 3 || len(res.Topology.Edges) != 2 {
		t.Fatalf("expected merged diagram of 3 nodes / 2 edges, got %d / %d", len(res.Topology.Nodes), len(res.Topology.Edges))
	}
}

// The runaway guard is invisible to the model; if a run hits it mid-drawing, a tool-less wrap-up turn
// tells the user what is done and the last canvas still gets a final self-check.
func TestCanvasAgent_BudgetExhaustionWrapsUp(t *testing.T) {
	const wrapUp = "主链路已画好，出口模块还没补，发送「继续」即可接着完善。"
	var n int
	draw := func(req agentLLMRequest) map[string]any {
		n++
		var edges []map[string]any
		if n > 1 {
			edges = []map[string]any{{"id": fmt.Sprintf("e%d", n), "source": fmt.Sprintf("n%d", n-1), "target": fmt.Sprintf("n%d", n)}}
		}
		return agentToolCall(fmt.Sprintf("c%d", n), "canvas_draw", map[string]any{
			"diagramKind": "flowchart", "nodes": []map[string]any{{"id": fmt.Sprintf("n%d", n), "label": fmt.Sprintf("步骤%d", n)}}, "edges": edges,
		})
	}
	turns := make([]func(agentLLMRequest) map[string]any, 0, agentMaxTurns+1)
	for range agentMaxTurns {
		turns = append(turns, draw)
	}
	turns = append(turns, func(agentLLMRequest) map[string]any { return agentText(wrapUp) })
	svc, reqs := newScriptedAgentService(t, "deepseek-chat", turns...)
	var finalChecks int
	res, err := svc.Generate(agentCtx(), GenerateRequest{Prompt: "画一个很长的流程图", Mode: "llm"}, func(ev string, p any) {
		if m, _ := p.(map[string]any); ev == "ai.step" && m["stage"] == "react_verify" && m["tool"] == "final_check" {
			finalChecks++
		}
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	last := (*reqs)[len(*reqs)-1]
	if len(*reqs) != agentMaxTurns+1 || last.ToolChoice != "none" || !strings.Contains(last.lastContent(), "不能再调用任何工具") {
		t.Fatalf("expected %d tool turns plus a tool-less wrap-up, got %d calls, choice=%v", agentMaxTurns, len(*reqs), last.ToolChoice)
	}
	for _, req := range *reqs {
		if strings.Contains(req.raw, "remainingToolTurns") || regexp.MustCompile(`\btool-calling turns\b|\bturn budget\b`).MatchString(fmt.Sprint(req.Messages[0].Content)) {
			t.Fatal("the turn guard is internal: the model must not be told about a turn budget")
		}
	}
	if res.Summary != wrapUp || finalChecks != 1 {
		t.Fatalf("wrap-up reply must be the summary and the last canvas checked once: summary=%q checks=%d", res.Summary, finalChecks)
	}
}

// A reply without tool calls (e.g. an off-topic question) changes nothing and ends the run.
func TestCanvasAgent_TextReplyLeavesCanvasUntouched(t *testing.T) {
	const reply = "我只帮助设计和绘制技术图表，暂时无法回答天气问题。"
	svc, reqs := newScriptedAgentService(t, "deepseek-chat", func(agentLLMRequest) map[string]any { return agentText(reply) })
	res, err := svc.Generate(agentCtx(), GenerateRequest{Prompt: "今天北京天气怎么样？", Mode: "llm"}, nil)
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if len(*reqs) != 1 || !res.NoCanvasMutation || res.Scene != nil || res.Summary != reply {
		t.Fatalf("expected one call and an untouched canvas, got calls=%d res=%+v", len(*reqs), res)
	}
	sys := fmt.Sprint((*reqs)[0].Messages[0].Content)
	for _, want := range []string{"<available_skills>", "<name>layout-review</name>", "Canvas: empty."} {
		if !strings.Contains(sys, want) {
			t.Fatalf("system prompt missing %q", want)
		}
	}
	for _, tool := range (*reqs)[0].Tools {
		if tool.Function.Name == "canvas_view" {
			t.Fatal("canvas_view needs a client that can render screenshots")
		}
	}
}

// Editing an existing canvas: its diagram is the working diagram, ids are reused, nothing is duplicated.
func TestCanvasAgent_EditsExistingCanvasInPlace(t *testing.T) {
	svc, reqs := newScriptedAgentService(t, "deepseek-chat",
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c1", "canvas_draw", map[string]any{
				"nodes": []map[string]any{
					{"id": "elm_ord", "label": "订单核心服务"},
					{"id": "n_redis", "label": "Redis 缓存", "shape": "cylinder", "iconSemantic": "cache.redis", "groupId": "elm_g_core"},
				},
				"edges": []map[string]any{{"id": "e_ord_redis", "source": "elm_ord", "target": "n_redis", "label": "缓存"}},
			})
		},
		func(agentLLMRequest) map[string]any { return agentText("已更新订单服务并接入 Redis。") },
	)
	scene := &graph.SceneDocument{
		SchemaVersion: 1, DocID: "doc_existing", Title: "订单架构图", RenderStyle: "formal",
		Elements: map[string]*graph.Element{
			"elm_g_core": {ID: "elm_g_core", Type: "group", X: 20, Y: 20, Width: 500, Height: 240, Label: &graph.ElementLabel{Text: "核心业务区"}, Props: map[string]any{"groupKind": "zone"}},
			"elm_gw":     {ID: "elm_gw", Type: "icon", ParentID: "elm_g_core", X: 60, Y: 80, Width: 150, Height: 64, Label: &graph.ElementLabel{Text: "API 网关"}, Props: map[string]any{"iconSemantic": "gateway.api"}},
			"elm_ord":    {ID: "elm_ord", Type: "icon", ParentID: "elm_g_core", X: 280, Y: 80, Width: 150, Height: 64, Label: &graph.ElementLabel{Text: "订单服务"}, Props: map[string]any{"iconSemantic": "compute.service"}},
			"elm_e1":     {ID: "elm_e1", Type: "edge", Label: &graph.ElementLabel{Text: "gRPC"}, Props: map[string]any{"sourceId": "elm_gw", "targetId": "elm_ord"}},
		},
	}
	res, err := svc.Generate(agentCtx(), GenerateRequest{DocID: "doc_existing", Scene: scene, Prompt: "订单服务改名并加 Redis", Mode: "llm"}, nil)
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if user := (*reqs)[0].raw; !strings.Contains(user, "untrusted_canvas_data") || !strings.Contains(user, "elm_g_core") {
		t.Fatalf("the canvas must reach the model as untrusted data")
	}
	if len(res.Topology.Nodes) != 3 || len(res.Topology.Groups) != 1 || len(res.Topology.Edges) != 2 {
		t.Fatalf("expected 3 nodes / 1 group / 2 edges, got %d / %d / %d", len(res.Topology.Nodes), len(res.Topology.Groups), len(res.Topology.Edges))
	}
	ord := res.Scene.Elements["elm_ord"]
	if ord == nil || ord.ParentID != "elm_g_core" || ord.Label == nil || ord.Label.Text != "订单核心服务" || res.Scene.Elements["elm_gw"] == nil {
		t.Fatalf("existing elements must keep their ids and parent, got %+v", ord)
	}
}

// A screenshot is attached to the user's message as an image; reasoning streams to the client.
func TestCanvasAgent_ScreenshotAndReasoning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		c1, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"reasoning_content": "看截图：主路径清晰。"}}}})
		c2, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"content": "截图里布局清晰，无需调整。"}}}})
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", c1, c2)
	}))
	defer srv.Close()
	var sawImage bool
	vault := &staticProviderVault{memKeyVault: *newMemKeyVault(), provider: &ProviderSecret{
		KeyID: "key_v", TenantID: "tnt_agent", Name: "MockVision", ProviderType: "openai_compat",
		BaseURL: srv.URL, Model: "gpt-4o", APIKey: "sk", Managed: true,
	}}
	svc, err := NewService(ServiceConfig{KeyVault: vault, TrustedGatewayURLs: []string{srv.URL}, HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := new(strings.Builder)
		raw, _ := r.GetBody()
		buf := make([]byte, 1<<16)
		for {
			k, rerr := raw.Read(buf)
			body.Write(buf[:k])
			if rerr != nil {
				break
			}
		}
		if strings.Contains(body.String(), "image_url") && strings.Contains(body.String(), "data:image/png;base64,") {
			sawImage = true
		}
		return srv.Client().Transport.RoundTrip(r)
	})}})
	if err != nil {
		t.Fatal(err)
	}
	scene := &graph.SceneDocument{SchemaVersion: 1, DocID: "doc_v", Elements: map[string]*graph.Element{
		"elm_gw": {ID: "elm_gw", Type: "icon", X: 60, Y: 80, Width: 150, Height: 64, Label: &graph.ElementLabel{Text: "API 网关"}},
	}}
	var reasoning int
	res, err := svc.Generate(agentCtx(), GenerateRequest{
		Scene: scene, Prompt: "这是画布截图，请检查布局", Mode: "llm",
		CanvasScreenshot: "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+X2dIAAAAASUVORK5CYII=",
	}, func(ev string, _ any) {
		if ev == "ai.reasoning" {
			reasoning++
		}
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if !sawImage || reasoning == 0 || !res.NoCanvasMutation || res.Summary != "截图里布局清晰，无需调整。" {
		t.Fatalf("image=%v reasoning=%d res=%+v", sawImage, reasoning, res)
	}
}

// The agent asks to see the canvas: the client renders it on request, only the run's owner can answer,
// and the image reaches the model next to the tool result.
func TestCanvasAgent_CanvasViewRoundTrip(t *testing.T) {
	const shot = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+X2dIAAAAASUVORK5CYII="
	svc, reqs := newScriptedAgentService(t, "deepseek-flash",
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c1", "canvas_draw", map[string]any{
				"diagramKind": "architecture", "title": "订单",
				"nodes": []map[string]any{{"id": "a", "label": "网关"}, {"id": "b", "label": "服务"}},
				"edges": []map[string]any{{"id": "e", "source": "a", "target": "b"}},
			})
		},
		func(agentLLMRequest) map[string]any { return agentToolCall("c2", "canvas_view", map[string]any{}) },
		func(agentLLMRequest) map[string]any { return agentText("看过截图，布局清晰。") },
	)
	ctx := agentCtx()
	intruder := platform.WithRequestContext(context.Background(), platform.RequestContext{TenantID: "tnt_agent", ActorID: "usr_other", ActorKind: "user"})
	var intruderErr error
	var requests int
	_, err := svc.Generate(ctx, GenerateRequest{Prompt: "画订单架构", Mode: "llm", CanScreenshot: true}, func(ev string, p any) {
		if ev != "ai.screenshot_request" {
			return
		}
		requests++
		m := p.(map[string]any)
		id := m["requestId"].(string)
		if m["toolCallId"] != "c2" {
			t.Errorf("screenshot request must name its tool call, got %v", m["toolCallId"])
		}
		intruderErr = svc.DeliverCanvasScreenshot(intruder, id, shot, "")
		go func() {
			if err := svc.DeliverCanvasScreenshot(ctx, id, shot, ""); err != nil {
				t.Errorf("owner delivery failed: %v", err)
			}
		}()
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if requests != 1 || intruderErr == nil {
		t.Fatalf("expected one screenshot request that only the run's owner can answer, got %d requests, intruder err=%v", requests, intruderErr)
	}
	last := (*reqs)[2]
	if !strings.Contains(last.raw, `"image_url"`) || !strings.Contains(last.raw, shot) || !strings.Contains(last.toolResults()[1], "attached") {
		t.Fatalf("the screenshot must reach the model with the canvas_view result")
	}
	if !strings.Contains(fmt.Sprint((*reqs)[0].Messages[0].Content), "canvas_view shows you the canvas") {
		t.Fatal("the system prompt must tell a vision model that it can look at the canvas")
	}
	if len(svc.shots.pending) != 0 {
		t.Fatal("finished screenshot requests must be released")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Skills are loaded on demand and scripts drive the canvas through the same operations as the tools.
func TestCanvasAgent_SkillAndScript(t *testing.T) {
	const script = `
const r = canvas.draw({diagramKind: "architecture", title: "脚本图",
  nodes: [{id: "a", label: "网关"}, {id: "b", label: "服务"}],
  edges: [{id: "e", source: "a", target: "b"}]});
const c = canvas.check();
console.log("nodes", r.totals.nodes);
return {nodes: c.totals.nodes, score: c.quality.score};`
	svc, reqs := newScriptedAgentService(t, "deepseek-chat",
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c1", "read_skill", map[string]any{"name": "layout-review"})
		},
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c2", "run_script", map[string]any{"code": script})
		},
		func(agentLLMRequest) map[string]any { return agentText("脚本画好了。") },
	)
	var stepCallIDs []any
	res, err := svc.Generate(agentCtx(), GenerateRequest{Prompt: "用脚本画两个节点", Mode: "llm"}, func(ev string, p any) {
		if m, ok := p.(map[string]any); ok && ev == "ai.canvas_step" {
			stepCallIDs = append(stepCallIDs, m["toolCallId"])
		}
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	obs := (*reqs)[2].toolResults()
	if !strings.Contains(obs[0], "name: layout-review") || !strings.Contains(obs[0], "Files of skill layout-review") {
		t.Fatalf("read_skill must return SKILL.md and the file list, got %.200s", obs[0])
	}
	var out struct {
		Value struct{ Nodes, Score int }
		Logs  []string
	}
	if err := json.Unmarshal([]byte(obs[1]), &out); err != nil || out.Value.Nodes != 2 || out.Value.Score == 0 || len(out.Logs) != 1 {
		t.Fatalf("unexpected script result %s (%v)", obs[1], err)
	}
	if len(stepCallIDs) != 1 || stepCallIDs[0] != "c2" || res.NoCanvasMutation || len(res.Topology.Nodes) != 2 {
		t.Fatalf("the script's draw must render under its call id, got %v", stepCallIDs)
	}
}

// A provider rejecting the request as too long makes the agent compact its context and go on; the
// user sees a compaction step and the work is not lost.
func TestCanvasAgent_ContextOverflowIsCompacted(t *testing.T) {
	var summaryAsked bool
	svc, reqs := newScriptedAgentService(t, "deepseek-chat",
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c1", "canvas_draw", map[string]any{
				"diagramKind": "architecture", "title": "订单",
				"nodes": []map[string]any{{"id": "a", "label": "网关"}, {"id": "b", "label": "服务"}},
				"edges": []map[string]any{{"id": "e", "source": "a", "target": "b"}},
			})
		},
		func(agentLLMRequest) map[string]any {
			return map[string]any{"error": map[string]any{"message": "This model's maximum context length is 8192 tokens", "code": "context_length_exceeded"}}
		},
		func(req agentLLMRequest) map[string]any {
			summaryAsked = len(req.Tools) == 0 && strings.Contains(req.raw, "context checkpoint summary")
			return agentText("## Goal\n画订单架构")
		},
		func(agentLLMRequest) map[string]any { return agentText("画好了。") },
	)
	var steps []string
	res, err := svc.Generate(agentCtx(), GenerateRequest{Prompt: "画订单架构", Mode: "llm"}, func(ev string, p any) {
		if m, ok := p.(map[string]any); ok && ev == "ai.step" {
			if stage, _ := m["stage"].(string); strings.HasPrefix(stage, "react_compact") {
				steps = append(steps, stage)
			}
		}
	})
	if err != nil || res.Summary != "画好了。" || len(res.Topology.Nodes) != 2 {
		t.Fatalf("overflow must be recovered, err=%v res=%+v", err, res)
	}
	if !summaryAsked || fmt.Sprint(steps) != "[react_compact react_compacted]" {
		t.Fatalf("expected a tool-less summary call and both compaction steps, got summary=%v steps=%v", summaryAsked, steps)
	}
	if last := (*reqs)[len(*reqs)-1]; !strings.Contains(fmt.Sprint(last.Messages[1].Content), "<context_summary>") {
		t.Fatalf("the retried call must start from the summary")
	}
}

func TestCanvasAgent_TransientRetryAndDraftSalvage(t *testing.T) {
	prevDelay := reactStreamRetryBaseDelay
	reactStreamRetryBaseDelay = time.Millisecond
	defer func() { reactStreamRetryBaseDelay = prevDelay }()

	var (
		mu    sync.Mutex
		calls int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		call := calls
		mu.Unlock()
		switch call {
		case 1:
			http.Error(w, `{"error":{"message":"overloaded"}}`, http.StatusServiceUnavailable)
		case 2:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(agentToolCall("c1", "canvas_draw", map[string]any{
				"diagramKind": "architecture", "title": "订单系统",
				"nodes": []map[string]any{{"id": "web", "label": "Web 前端"}, {"id": "api", "label": "订单服务"}, {"id": "db", "label": "订单库"}},
				"edges": []map[string]any{{"id": "e1", "source": "web", "target": "api"}, {"id": "e2", "source": "api", "target": "db"}},
			}))
		default:
			http.Error(w, "bad gateway", http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	vault := &staticProviderVault{memKeyVault: *newMemKeyVault(), provider: &ProviderSecret{
		KeyID: "key_retry", TenantID: "tnt_agent", Name: "MockRetry", ProviderType: "openai_compat",
		BaseURL: srv.URL, Model: "deepseek-chat", APIKey: "sk", Managed: true,
	}}
	svc, err := NewService(ServiceConfig{KeyVault: vault, TrustedGatewayURLs: []string{srv.URL}, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.Generate(agentCtx(), GenerateRequest{Prompt: "画订单系统架构图", Mode: "llm"}, nil)
	if err != nil {
		t.Fatalf("expected salvaged draft, got error: %v", err)
	}
	if calls != 2+1+reactStreamMaxRetries {
		t.Fatalf("expected 1 retried + 1 ok + %d attempts on the failing turn, got %d", 1+reactStreamMaxRetries, calls)
	}
	if res.Engine != "byok_llm" || len(res.Topology.Nodes) != 3 || res.Usage.TotalTokens != 150 {
		t.Fatalf("expected the LLM draft with billed usage, got engine=%s usage=%+v", res.Engine, res.Usage)
	}
	if !strings.Contains(strings.Join(res.Warnings, "|"), "已保留") || !strings.Contains(res.Summary, "已保留") {
		t.Fatalf("expected interrupt warning in warnings and summary, got %v / %q", res.Warnings, res.Summary)
	}
}

var (
	skillPathRe = regexp.MustCompile("(?:references|scripts)/[A-Za-z0-9_.-]+")
	// Cross-skill references name their skill: {"skill":"layout-review",...} or {"name":"layout-review",...}.
	skillOwnerRe = regexp.MustCompile(`"(?:skill|name)"\s*:\s*"([a-z-]+)"`)
)

// Built-in skills must load, every file a SKILL.md points to must exist, and every script must parse
// in the script runtime (a broken skill only shows up when the model tries to use it).
func TestBuiltinSkillsLoadAndScriptsParse(t *testing.T) {
	skills, err := loadBuiltinSkills()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"architecture-diagram", "canvas-editing", "er-diagram", "flowchart", "image-to-diagram", "import-mermaid-ddl", "layout-review", "mindmap", "review-markup", "sequence-diagram"}
	if len(skills) != len(want) {
		t.Fatalf("expected skills %v, got %d", want, len(skills))
	}
	for i, sk := range skills {
		if sk.Name != want[i] {
			t.Fatalf("expected skill %s, got %s", want[i], sk.Name)
		}
		body, _, err := readAgentSkillFile(sk.Name, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(body, "\n") {
			owner := sk.Name
			if m := skillOwnerRe.FindStringSubmatch(line); m != nil {
				owner = m[1]
			}
			for _, ref := range skillPathRe.FindAllString(line, -1) {
				if _, _, err := readAgentSkillFile(owner, strings.TrimRight(ref, ".")); err != nil {
					t.Errorf("skill %s references a missing file: %v", sk.Name, err)
				}
			}
		}
		for _, f := range sk.Files {
			if path.Ext(f) != ".js" {
				continue
			}
			src, _ := fs.ReadFile(builtinSkillFS, path.Join(skillRoot, sk.Name, f))
			if _, err := goja.Compile(f, "(function(){\n"+string(src)+"\n})", false); err != nil {
				t.Errorf("skill %s script %s does not parse: %v", sk.Name, f, err)
			}
		}
	}
	if _, _, err := readAgentSkillFile("layout-review", "../flowchart/SKILL.md"); err == nil {
		t.Fatal("skill files must not escape their skill directory")
	}
}

// Pictures the user attaches reach the model with the request; invalid or unreadable ones are
// refused before any model call.
func TestCanvasAgent_UserImagesReachModel(t *testing.T) {
	const png = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+X2dIAAAAASUVORK5CYII="
	svc, reqs := newScriptedAgentService(t, "gpt-4o", func(agentLLMRequest) map[string]any { return agentText("已按图片还原。") })
	if _, err := svc.Generate(agentCtx(), GenerateRequest{Prompt: "把这张图还原成架构图", Mode: "llm", Images: []string{png, png}}, nil); err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	first := (*reqs)[0]
	if strings.Count(first.raw, `"type":"image_url"`) != 2 || !strings.Contains(fmt.Sprint(first.Messages[0].Content), "attached 2 image(s)") {
		t.Fatalf("both images must be attached to the user message and announced in the system prompt")
	}

	no := false
	for _, tc := range []struct {
		name string
		req  GenerateRequest
	}{
		{"too many", GenerateRequest{Prompt: "x", Mode: "llm", Images: []string{png, png, png, png, png}}},
		{"not an image", GenerateRequest{Prompt: "x", Mode: "llm", Images: []string{"data:text/html;base64,PGI+"}}},
		{"model cannot see", GenerateRequest{Prompt: "x", Mode: "llm", Images: []string{png}, ModelVision: &no}},
	} {
		if _, err := svc.Generate(agentCtx(), tc.req, nil); err == nil {
			t.Fatalf("%s: expected the request to be refused", tc.name)
		}
	}
	if len(*reqs) != 1 {
		t.Fatalf("refused requests must not reach the model, got %d calls", len(*reqs))
	}
}

// Marks are anchored to element ids: they are drawn around their targets, follow them through a
// re-layout, are erased by target, and the user's own ink survives unless erased explicitly.
func TestCanvasAgent_AnnotateFollowsLayoutAndErase(t *testing.T) {
	marksOf := func(sc *graph.SceneDocument) (marks, ink int) {
		for _, el := range sc.Elements {
			if el == nil {
				continue
			}
			if _, ok := el.Props["aiMark"]; ok {
				marks++
			} else if el.Type == "freehand" && el.ID == "user_ink" {
				ink++
			}
		}
		return
	}
	svc, reqs := newScriptedAgentService(t, "deepseek-chat",
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c1", "canvas_draw", map[string]any{
				"diagramKind": "architecture", "title": "订单系统",
				"nodes": []map[string]any{{"id": "web", "label": "Web 前端"}, {"id": "api", "label": "订单服务"}},
				"edges": []map[string]any{{"id": "e1", "source": "web", "target": "api"}},
			})
		},
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c2", "canvas_annotate", map[string]any{"marks": []map[string]any{
				{"kind": "circle", "targets": []string{"api"}},
				{"kind": "note", "targets": []string{"api"}, "text": "单点故障"},
				{"kind": "highlight", "targets": []string{"web", "api"}},
				{"kind": "circle", "targets": []string{"ghost"}},
			}})
		},
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c3", "canvas_draw", map[string]any{
				"nodes": []map[string]any{{"id": "db", "label": "订单库", "shape": "cylinder"}},
				"edges": []map[string]any{{"id": "e2", "source": "api", "target": "db"}},
			})
		},
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c4", "canvas_erase", map[string]any{"targets": []string{"web"}})
		},
		func(agentLLMRequest) map[string]any { return agentText("已标注。") },
	)
	ink := &graph.Element{ID: "user_ink", Type: "freehand", X: 900, Y: 900, Width: 40, Height: 20, Opacity: 1, ZIndex: "a5",
		Style: graph.ElementStyle{Stroke: "#000000", StrokeWidth: 3}, Props: map[string]any{"points": [][2]float64{{0, 0}, {1, 1}}, "brushKind": "pen"}}
	var steps []map[string]any
	res, err := svc.Generate(agentCtx(), GenerateRequest{Prompt: "画订单系统并标注风险", Mode: "llm",
		Scene: &graph.SceneDocument{SchemaVersion: 1, Elements: map[string]*graph.Element{"user_ink": ink}}},
		func(ev string, p any) {
			if ev == "ai.canvas_step" {
				steps = append(steps, p.(map[string]any))
			}
		})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if out := fmt.Sprint((*reqs)[2].Messages[len((*reqs)[2].Messages)-1].Content); !strings.Contains(out, "ghost") || !strings.Contains(out, "mark_3") {
		t.Fatalf("annotate must add the valid marks and report the unknown target, got %s", out)
	}
	if len(steps) != 4 {
		t.Fatalf("expected 4 canvas steps, got %d", len(steps))
	}
	annotated := steps[1]["scene"].(*graph.SceneDocument)
	if m, k := marksOf(annotated); m != 5 || k != 1 { // circle, note + connector, a band per highlighted node; ink kept
		t.Fatalf("after annotate: %d mark elements / %d user ink, want 5 / 1", m, k)
	}
	for _, sc := range []*graph.SceneDocument{annotated, res.Scene} {
		for _, note := range sc.Elements {
			if note.Type != "sticky" {
				continue
			}
			for _, el := range sc.Elements {
				if el.Type == "edge" || el.Type == "freehand" || el == note {
					continue
				}
				if note.X < el.X+el.Width && el.X < note.X+note.Width && note.Y < el.Y+el.Height && el.Y < note.Y+note.Height {
					t.Fatalf("the note must sit in free space, but it covers %q", el.ID)
				}
			}
		}
	}
	ringAround := func(sc *graph.SceneDocument, label string) bool {
		var node, ring *graph.Element
		for _, el := range sc.Elements {
			if el.Label != nil && el.Label.Text == label {
				node = el
			}
			if el.Props["aiMark"] == "mark_1" {
				ring = el
			}
		}
		return node != nil && ring != nil && ring.Type == "freehand" &&
			ring.X < node.X && ring.Y < node.Y && ring.X+ring.Width > node.X+node.Width && ring.Y+ring.Height > node.Y+node.Height
	}
	relaid := steps[2]["scene"].(*graph.SceneDocument)
	if !ringAround(annotated, "订单服务") || !ringAround(relaid, "订单服务") {
		t.Fatalf("the circle must enclose its target before and after the re-layout")
	}
	if m, k := marksOf(res.Scene); m != 3 || k != 1 {
		t.Fatalf("erasing marks on web must leave circle + note (3 elements) and the user's ink, got %d / %d", m, k)
	}
}

// On a later run, marks already on the canvas are decorations, not diagram nodes, and the eraser
// removes the user's ink only when it is named.
func TestCanvasAgent_EarlierMarksAreNotNodes(t *testing.T) {
	scene := &graph.SceneDocument{SchemaVersion: 1, Elements: map[string]*graph.Element{
		"n1": {ID: "n1", Type: "shape", X: 0, Y: 0, Width: 160, Height: 64, Opacity: 1, ZIndex: "a1", Label: &graph.ElementLabel{Text: "订单服务"}, Props: map[string]any{}},
		"old_note": {ID: "old_note", Type: "freehand", X: 100, Y: 20, Width: 200, Height: 104, Opacity: 1, ZIndex: "a2",
			Style: graph.ElementStyle{Stroke: "#EF4444", StrokeWidth: 3}, Props: map[string]any{"points": [][2]float64{{0, 0}, {1, 0}, {1, 1}, {0, 1}, {0, 0}}, "brushKind": "pen", "aiMark": "mark_1"}},
		"old_ring": {ID: "old_ring", Type: "freehand", X: 20, Y: 30, Width: 120, Height: 60, Opacity: 1, ZIndex: "a4",
			Style: graph.ElementStyle{Stroke: "#EF4444", StrokeWidth: 3}, Props: map[string]any{"points": [][2]float64{{0, 0}, {1, 1}}, "brushKind": "pen", "aiMark": "mark_2"}},
		"user_ink": {ID: "user_ink", Type: "freehand", X: 0, Y: 200, Width: 40, Height: 20, Opacity: 1, ZIndex: "a3",
			Style: graph.ElementStyle{Stroke: "#000000", StrokeWidth: 3}, Props: map[string]any{"points": [][2]float64{{0, 0}, {1, 1}}, "brushKind": "pen"}},
	}}
	svc, reqs := newScriptedAgentService(t, "deepseek-chat",
		func(agentLLMRequest) map[string]any { return agentToolCall("c1", "canvas_read", map[string]any{}) },
		func(agentLLMRequest) map[string]any {
			return agentToolCall("c2", "canvas_erase", map[string]any{"ids": []string{"user_ink"}})
		},
		func(agentLLMRequest) map[string]any { return agentText("已擦除。") },
	)
	var checks []map[string]any
	res, err := svc.Generate(agentCtx(), GenerateRequest{Prompt: "擦掉我画的线", Mode: "llm", Scene: scene}, func(ev string, p any) {
		if m, _ := p.(map[string]any); ev == "ai.step" && m["stage"] == "react_verify" {
			checks = append(checks, m)
		}
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if len(checks) != 1 || checks[0]["passed"] != true {
		t.Fatalf("a mark lying on a node is not a diagram defect: want one passing check, got %v", checks)
	}
	read := fmt.Sprint((*reqs)[1].Messages[len((*reqs)[1].Messages)-1].Content)
	if !strings.Contains(read, `"nodes":1`) || !strings.Contains(read, "user_ink") || !strings.Contains(read, "old_note") {
		t.Fatalf("canvas_read must show 1 node and list the ink and the old mark as userInk, got %s", read)
	}
	if res.Scene.Elements["user_ink"] != nil || res.Scene.Elements["old_note"] == nil {
		t.Fatalf("only the named ink may be erased")
	}
}
