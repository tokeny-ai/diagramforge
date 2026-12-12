package codec

import (
	"context"
	"testing"
)

func TestImportMermaidSingleLineSemicolon(t *testing.T) {
	svc := NewCodecService(nil)
	src := `graph LR; A[用户]-->B{鉴权}; B-->|通过|C[订单服务]; B-->|拒绝|D[401报错]`

	res, err := svc.ImportMermaid(context.Background(), src, ImportOptions{})
	if err != nil {
		t.Fatalf("ImportMermaid single-line semicolon failed: %v", err)
	}
	if res.DetectedDialect != "mermaid:flowchart" {
		t.Fatalf("expected mermaid:flowchart, got %q", res.DetectedDialect)
	}
	if res.Stats.Nodes != 4 {
		t.Fatalf("expected 4 nodes, got %d", res.Stats.Nodes)
	}
	if res.Stats.Edges != 3 {
		t.Fatalf("expected 3 edges, got %d", res.Stats.Edges)
	}

	var foundUser, foundAuthDiamond, foundOrder, found401 bool
	edgeLabels := make(map[string]bool)
	for _, el := range res.Scene.Elements {
		if el == nil || el.IsDeleted {
			continue
		}
		if el.Type == "edge" {
			if el.Label != nil && el.Label.Text != "" {
				edgeLabels[el.Label.Text] = true
			}
			continue
		}
		lbl := ""
		if el.Label != nil {
			lbl = el.Label.Text
		}
		switch lbl {
		case "用户":
			foundUser = true
		case "鉴权":
			if el.Props["shapeKind"] != "diamond" {
				t.Fatalf("expected {鉴权} shapeKind=diamond, got %v", el.Props["shapeKind"])
			}
			foundAuthDiamond = true
		case "订单服务":
			foundOrder = true
		case "401报错":
			found401 = true
		}
	}
	if !foundUser || !foundAuthDiamond || !foundOrder || !found401 {
		t.Fatalf("missing expected nodes: user=%v authDiamond=%v order=%v err401=%v", foundUser, foundAuthDiamond, foundOrder, found401)
	}
	if !edgeLabels["通过"] || !edgeLabels["拒绝"] {
		t.Fatalf("missing expected edge labels 通过/拒绝, got %+v", edgeLabels)
	}
}

func TestImportMermaidSemicolonInsideLabelsAndEntities(t *testing.T) {
	svc := NewCodecService(nil)
	src := `flowchart LR; A["网关; 限流 &amp; 鉴权"]-->|通过; 放行|B[业务服务 #quot;Core#quot;]; B-->C[(主库)]`

	res, err := svc.ImportMermaid(context.Background(), src, ImportOptions{})
	if err != nil {
		t.Fatalf("ImportMermaid with semicolons in labels/entities failed: %v", err)
	}
	if res.Stats.Nodes != 3 {
		t.Fatalf("expected 3 nodes, got %d", res.Stats.Nodes)
	}
	if res.Stats.Edges != 2 {
		t.Fatalf("expected 2 edges, got %d", res.Stats.Edges)
	}

	foundPipeSemi := false
	for _, el := range res.Scene.Elements {
		if el != nil && el.Type == "edge" && el.Label != nil && el.Label.Text == "通过; 放行" {
			foundPipeSemi = true
		}
	}
	if !foundPipeSemi {
		t.Fatal("expected pipe edge label containing semicolon to remain intact")
	}
}

func TestImportMermaidSingleLineSequence(t *testing.T) {
	svc := NewCodecService(nil)
	src := `sequenceDiagram; Alice->>Bob: Hello; Bob-->>Alice: OK`

	res, err := svc.ImportMermaid(context.Background(), src, ImportOptions{})
	if err != nil {
		t.Fatalf("ImportMermaid single-line sequence failed: %v", err)
	}
	if res.DetectedDialect != "mermaid:sequence" {
		t.Fatalf("expected mermaid:sequence, got %q", res.DetectedDialect)
	}
	if res.Stats.Nodes != 2 || res.Stats.Edges != 2 {
		t.Fatalf("expected 2 participants and 2 messages, got nodes=%d edges=%d", res.Stats.Nodes, res.Stats.Edges)
	}
}

func TestImportMermaidParticipantAliasAfterCaseExpandingRunes(t *testing.T) {
	// 'Ⱥ' (2 bytes) lowercases to 'ⱥ' (3 bytes); locating " as " in the lowered string
	// used to yield an offset past the end of the original and panic when slicing.
	svc := NewCodecService(nil)
	src := "sequenceDiagram\nparticipant ȺȺȺȺ as X\nȺȺȺȺ->>B: hi"
	res, err := svc.ImportMermaid(context.Background(), src, ImportOptions{})
	if err != nil {
		t.Fatalf("ImportMermaid failed: %v", err)
	}
	foundAlias := false
	for _, el := range res.Scene.Elements {
		if el.Label != nil && el.Label.Text == "X" && el.Metadata["mermaidKey"] == "ȺȺȺȺ" {
			foundAlias = true
		}
	}
	if !foundAlias {
		t.Fatal("expected participant ȺȺȺȺ with alias X")
	}
}
