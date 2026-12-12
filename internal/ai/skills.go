package ai

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/codec"
	"github.com/tokeny-ai/diagramforge/internal/collab"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/layout"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// OfflineSkillEngine executes the 4 deterministic zero-API-key skills purely in Go (D06 §6.3).
type OfflineSkillEngine struct {
	catalog      CatalogProvider
	layoutEngine layout.LayoutEngine
	codecService codec.CodecService
}

// NewOfflineSkillEngine constructs an OfflineSkillEngine.
func NewOfflineSkillEngine(catalog CatalogProvider, layEngine layout.LayoutEngine, codecSvc codec.CodecService) *OfflineSkillEngine {
	if catalog == nil {
		catalog = NewDefaultIconCatalog()
	}
	if layEngine == nil {
		layEngine = layout.NewEngine()
	}
	if codecSvc == nil {
		codecSvc = codec.NewCodecService(nil)
	}
	return &OfflineSkillEngine{
		catalog:      catalog,
		layoutEngine: layEngine,
		codecService: codecSvc,
	}
}

// ListSkills returns metadata for the 4 built-in offline zero-key skills.
func (e *OfflineSkillEngine) ListSkills() []map[string]any {
	return []map[string]any{
		{"id": "generate_from_pattern", "name": "智能架构模式生成", "requiresApiKey": false, "description": "根据中英文自然语言意图离线拼装 12+ 专业行业拓扑（含分组、图标、正交边与演播帧）"},
		{"id": "auto_beautify", "name": "一键对齐与智能美化", "requiresApiKey": false, "description": "网格吸附对齐 + Sugiyama 分层排布 + 正交避障重路由，消除重叠与穿模"},
		{"id": "architecture_audit", "name": "8 维工程架构体检", "requiresApiKey": false, "description": "8 条确定性工程规则扫描（公网直连 DB、SPOF、缺缓存、Tarjan 循环依赖等）并附一键修复 Patch"},
		{"id": "ddl_or_mermaid_enhance", "name": "SQL DDL / Mermaid 语义升维", "requiresApiKey": false, "description": "将 SQL DDL（含 MySQL/PG/DM8/Kingbase）或 Mermaid 自动业务域聚类分组并匹配语义图标"},
	}
}

// ============================================================================
// Skill 1: generate_from_pattern (12+ domain patterns + dynamic tech slot substitution)
// ============================================================================

type patternRule struct {
	id       string
	keywords map[string]int
	build    func(prompt string) *SemanticTopologyV1
}

// GenerateFromPattern generates a complete coordinate-free SemanticTopologyV1 and compiles it
// deterministically via internal/layout without any external LLM or API key.
func (e *OfflineSkillEngine) GenerateFromPattern(ctx context.Context, prompt, diagramKind string) (*SemanticTopologyV1, *CompiledResult, error) {
	if len(prompt) > MaxPromptBytes {
		return nil, nil, ErrPromptTooLarge("prompt exceeds 32KB limit")
	}
	topo := e.BuildPatternTopology(prompt, diagramKind)
	compiled, err := CompileTopologyToScene(ctx, topo, e.catalog, e.layoutEngine)
	if err != nil {
		return nil, nil, err
	}
	return topo, compiled, nil
}

// BuildPatternTopology scores the prompt against 12+ built-in architectural patterns and applies tech-stack slot substitution.
func (e *OfflineSkillEngine) BuildPatternTopology(prompt, diagramKind string) *SemanticTopologyV1 {
	lower := strings.ToLower(strings.TrimSpace(prompt))
	patterns := builtinPatterns()

	bestScore := 0
	var bestPattern *patternRule
	for i := range patterns {
		p := &patterns[i]
		score := 0
		for kw, weight := range p.keywords {
			if strings.Contains(lower, kw) {
				score += weight
			}
		}
		// Boost by explicit diagramKind hint
		if diagramKind != "" {
			switch diagramKind {
			case "er":
				if p.id == "database_er" {
					score += 6
				}
			case "wireframe":
				if p.id == "saas_wireframe" {
					score += 6
				}
			case "flowchart", "swimlane":
				if p.id == "approval_workflow" {
					score += 4
				}
			case "mindmap":
				if p.id == "product_mindmap" {
					score += 12
				}
			case "sequence":
				if p.id == "api_sequence" {
					score += 12
				}
			case "uml":
				if p.id == "domain_uml" {
					score += 12
				}
			}
		}
		if score > bestScore {
			bestScore = score
			bestPattern = p
		}
	}

	var topo *SemanticTopologyV1
	if bestPattern != nil && bestScore > 0 {
		topo = bestPattern.build(prompt)
	} else {
		topo = buildFallback3TierTopology(prompt, diagramKind)
	}

	applyTechSlotSubstitutions(topo, lower)
	return topo
}

func applyTechSlotSubstitutions(topo *SemanticTopologyV1, lowerPrompt string) {
	// Substitute database, cache, queue, language/framework slots if explicitly requested in prompt
	dbLabel, dbIcon := "", ""
	switch {
	case strings.Contains(lowerPrompt, "postgresql") || strings.Contains(lowerPrompt, "postgres") || containsASCIIWord(lowerPrompt, "pg"):
		dbLabel, dbIcon = "PostgreSQL 主从集群", "db.postgres"
	case strings.Contains(lowerPrompt, "mysql"):
		dbLabel, dbIcon = "MySQL 8.0 主从集群", "db.mysql"
	case strings.Contains(lowerPrompt, "达梦") || strings.Contains(lowerPrompt, "dm8"):
		dbLabel, dbIcon = "达梦 DM8 主备集群", "db.relational"
	case strings.Contains(lowerPrompt, "人大金仓") || strings.Contains(lowerPrompt, "kingbase"):
		dbLabel, dbIcon = "人大金仓 KingbaseES", "db.postgres"
	case strings.Contains(lowerPrompt, "mongodb") || strings.Contains(lowerPrompt, "mongo"):
		dbLabel, dbIcon = "MongoDB 副本集", "db.document"
	}

	mqLabel, mqIcon := "", ""
	switch {
	case strings.Contains(lowerPrompt, "kafka"):
		mqLabel, mqIcon = "Kafka 事件总线", "mq.kafka"
	case strings.Contains(lowerPrompt, "rabbitmq"):
		mqLabel, mqIcon = "RabbitMQ 消息队列", "mq.rabbitmq"
	case strings.Contains(lowerPrompt, "rocketmq"):
		mqLabel, mqIcon = "RocketMQ 事务消息", "mq.queue"
	case strings.Contains(lowerPrompt, "pulsar"):
		mqLabel, mqIcon = "Apache Pulsar", "mq.stream"
	}

	langHint := ""
	switch {
	case strings.Contains(lowerPrompt, "golang") || containsASCIIWord(lowerPrompt, "go") || strings.Contains(lowerPrompt, "go语言"):
		langHint = "Go / gRPC"
	case strings.Contains(lowerPrompt, "spring") || containsASCIIWord(lowerPrompt, "java"):
		langHint = "Java / Spring Cloud"
	case strings.Contains(lowerPrompt, "rust"):
		langHint = "Rust / Tonic"
	case strings.Contains(lowerPrompt, "python") || strings.Contains(lowerPrompt, "fastapi"):
		langHint = "Python / FastAPI"
	}

	for i := range topo.Nodes {
		n := &topo.Nodes[i]
		if dbLabel != "" && n.RoleTag == "database" && n.IconSemantic != "db.vector" && n.Shape != "er_entity" {
			n.Label = dbLabel
			n.IconSemantic = dbIcon
		}
		if mqLabel != "" && n.RoleTag == "queue" {
			n.Label = mqLabel
			n.IconSemantic = mqIcon
		}
		if langHint != "" && n.RoleTag == "service" && n.SubLabel != "" {
			if !strings.Contains(n.SubLabel, langHint) {
				n.SubLabel = langHint + " · " + n.SubLabel
			}
		}
	}
}

func builtinPatterns() []patternRule {
	return []patternRule{
		{
			id: "rag_ai_agent",
			keywords: map[string]int{
				"rag": 10, "agent": 9, "llm": 8, "大模型": 8, "知识库": 8, "向量": 7,
				"ai": 5, "embedding": 7, "milvus": 7, "mcp": 5, "对话": 4, "智能体": 9,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "architecture", Title: "企业级 RAG & AI Agent 智能体架构",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_client", Label: "交互接入层", Kind: "zone", Tone: "blue"},
						{ID: "g_agent", Label: "AI Agent 编排核心", Kind: "cluster", Tone: "purple"},
						{ID: "g_knowledge", Label: "向量知识与模型网关", Kind: "zone", Tone: "green"},
					},
					Nodes: []TopologyNode{
						{ID: "n_web", Label: "AI Copilot 前端", SubLabel: "SSE 流式渲染", Shape: "rounded", IconSemantic: "client.browser", GroupID: "g_client", LayerHint: 0, RoleTag: "public_entry", ReplicaHint: "ha"},
						{ID: "n_gw", Label: "AI 安全网关", SubLabel: "鉴权 / 敏感词护栏 / 限流", Shape: "hexagon", IconSemantic: "gateway.api", GroupID: "g_client", LayerHint: 1, RoleTag: "gateway", ReplicaHint: "ha"},
						{ID: "n_orch", Label: "Agent 编排引擎", SubLabel: "意图路由 / ReAct / MCP 工具", Shape: "rounded", IconSemantic: "ai.agent", GroupID: "g_agent", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_embed", Label: "文档切片与向量化", SubLabel: "Embedding Pipeline", Shape: "rounded", IconSemantic: "ai.embedding", GroupID: "g_agent", LayerHint: 2, RoleTag: "worker", ReplicaHint: "ha"},
						{ID: "n_cache", Label: "Redis 语义缓存", SubLabel: "对话上下文 / 热点命中", Shape: "cylinder", IconSemantic: "cache.redis", GroupID: "g_knowledge", LayerHint: 3, RoleTag: "cache", ReplicaHint: "ha"},
						{ID: "n_vec", Label: "向量数据库", SubLabel: "Milvus / pgvector 混合检索", Shape: "cylinder", IconSemantic: "db.vector", GroupID: "g_knowledge", LayerHint: 3, RoleTag: "database", ReplicaHint: "cluster"},
						{ID: "n_llm", Label: "多模型推理网关", SubLabel: "DeepSeek / Qwen / Ollama", Shape: "cloud", IconSemantic: "ai.llm", GroupID: "g_knowledge", LayerHint: 3, RoleTag: "external", ReplicaHint: "ha"},
						{ID: "n_obs", Label: "Token 与评估监控", SubLabel: "Trace / 幻觉指标", Shape: "rounded", IconSemantic: "obs.dashboard", LayerHint: 3, RoleTag: "monitoring", ReplicaHint: "ha"},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "n_web", Target: "n_gw", Label: "HTTPS / SSE", Kind: "sync"},
						{ID: "e2", Source: "n_gw", Target: "n_orch", Label: "gRPC", Kind: "sync"},
						{ID: "e3", Source: "n_orch", Target: "n_cache", Label: "语义缓存", Kind: "data"},
						{ID: "e4", Source: "n_orch", Target: "n_vec", Label: "Top-K 召回", Kind: "data"},
						{ID: "e5", Source: "n_embed", Target: "n_vec", Label: "向量入库", Kind: "async", Style: "dashed"},
						{ID: "e6", Source: "n_orch", Target: "n_llm", Label: "Prompt 推理", Kind: "sync"},
						{ID: "e7", Source: "n_orch", Target: "n_obs", Label: "OTel Trace", Kind: "async", Style: "dashed"},
					},
					Frames: []TopologyFrame{
						{ID: "f_entry", Title: "1. 安全接入与意图编排", Order: 1, MemberIDs: []string{"g_client", "g_agent"}},
						{ID: "f_rag", Title: "2. 知识召回与模型推理", Order: 2, MemberIDs: []string{"g_knowledge", "n_obs"}},
					},
				}
			},
		},
		{
			id: "ecommerce_payment",
			keywords: map[string]int{
				"支付": 10, "清结算": 10, "收银台": 9, "风控": 7, "对账": 8, "账务": 8,
				"payment": 10, "checkout": 8, "billing": 8, "stripe": 6, "交易": 5,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "architecture", Title: "高可用电商支付与清结算架构",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_entry", Label: "收银台与安全接入", Kind: "zone", Tone: "blue"},
						{ID: "g_pay", Label: "支付与风控核心域", Kind: "cluster", Tone: "purple"},
						{ID: "g_ledger", Label: "账务清结算与持久化", Kind: "zone", Tone: "green"},
					},
					Nodes: []TopologyNode{
						{ID: "n_app", Label: "App / Web 收银台", SubLabel: "HTTPS / 签名防篡改", Shape: "rounded", IconSemantic: "client.mobile", GroupID: "g_entry", LayerHint: 0, RoleTag: "public_entry", ReplicaHint: "ha"},
						{ID: "n_gw", Label: "支付安全网关", SubLabel: "WAF / 双向 TLS / 幂等", Shape: "hexagon", IconSemantic: "gateway.api", GroupID: "g_entry", LayerHint: 1, RoleTag: "gateway", ReplicaHint: "ha"},
						{ID: "n_risk", Label: "实时风控引擎", SubLabel: "规则引擎 / 反欺诈", Shape: "rounded", IconSemantic: "security.firewall", GroupID: "g_pay", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_pay", Label: "支付核心服务", SubLabel: "状态机 / 幂等扣款", Shape: "rounded", IconSemantic: "biz.payment", GroupID: "g_pay", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_redis", Label: "Redis 分布式锁", SubLabel: "防重提交 / 限额计数", Shape: "cylinder", IconSemantic: "cache.redis", GroupID: "g_ledger", LayerHint: 3, RoleTag: "cache", ReplicaHint: "ha"},
						{ID: "n_mq", Label: "Kafka 事务消息", SubLabel: "异步通知与对账流", Shape: "rounded", IconSemantic: "mq.kafka", GroupID: "g_ledger", LayerHint: 3, RoleTag: "queue", ReplicaHint: "cluster"},
						{ID: "n_db", Label: "复式账务主库", SubLabel: "PostgreSQL 强一致主从", Shape: "cylinder", IconSemantic: "db.postgres", GroupID: "g_ledger", LayerHint: 3, RoleTag: "database", ReplicaHint: "ha"},
						{ID: "n_channel", Label: "外部清结算渠道", SubLabel: "银联 / 支付宝 / 微信", Shape: "cloud", IconSemantic: "biz.payment", LayerHint: 4, RoleTag: "external", ReplicaHint: "ha"},
						{ID: "n_obs", Label: "交易监控告警", SubLabel: "SLA / 资损对账告警", Shape: "rounded", IconSemantic: "obs.alert", LayerHint: 4, RoleTag: "monitoring", ReplicaHint: "ha"},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "n_app", Target: "n_gw", Label: "HTTPS", Kind: "sync"},
						{ID: "e2", Source: "n_gw", Target: "n_risk", Label: "风控校验", Kind: "sync"},
						{ID: "e3", Source: "n_risk", Target: "n_pay", Label: "放行下单", Kind: "sync"},
						{ID: "e4", Source: "n_pay", Target: "n_redis", Label: "幂等锁", Kind: "data"},
						{ID: "e5", Source: "n_pay", Target: "n_db", Label: "借贷记账", Kind: "data"},
						{ID: "e6", Source: "n_pay", Target: "n_mq", Label: "PaySucceeded", Kind: "async", Style: "dashed"},
						{ID: "e7", Source: "n_pay", Target: "n_channel", Label: "渠道扣款", Kind: "sync"},
						{ID: "e8", Source: "n_mq", Target: "n_obs", Label: "实时对账监控", Kind: "async", Style: "dashed"},
					},
					Frames: []TopologyFrame{
						{ID: "f1", Title: "1. 支付风控链路", Order: 1, MemberIDs: []string{"g_entry", "g_pay"}},
						{ID: "f2", Title: "2. 账务落库与渠道清算", Order: 2, MemberIDs: []string{"g_ledger", "n_channel", "n_obs"}},
					},
				}
			},
		},
		{
			id: "microservices",
			keywords: map[string]int{
				"微服务": 10, "microservice": 10, "电商": 7, "订单": 7, "高并发": 7, "网关": 5,
				"redis": 4, "kafka": 4, "spring": 6, "grpc": 5, "秒杀": 7, "分布式": 6,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "architecture", Title: "高并发分布式微服务架构",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_edge", Label: "流量接入与网关层", Kind: "zone", Tone: "blue"},
						{ID: "g_biz", Label: "核心业务微服务域", Kind: "cluster", Tone: "slate"},
						{ID: "g_data", Label: "存储与中间件层", Kind: "zone", Tone: "green"},
					},
					Nodes: []TopologyNode{
						{ID: "n_client", Label: "Web / 小程序客户端", SubLabel: "CDN 加速", Shape: "rounded", IconSemantic: "client.browser", GroupID: "g_edge", LayerHint: 0, RoleTag: "public_entry", ReplicaHint: "ha"},
						{ID: "n_lb", Label: "负载均衡 LB", SubLabel: "L7 流量分发", Shape: "hexagon", IconSemantic: "gateway.lb", GroupID: "g_edge", LayerHint: 1, RoleTag: "gateway", ReplicaHint: "ha"},
						{ID: "n_gw", Label: "API Gateway", SubLabel: "JWT 鉴权 / 限流熔断", Shape: "hexagon", IconSemantic: "gateway.api", GroupID: "g_edge", LayerHint: 1, RoleTag: "gateway", ReplicaHint: "cluster"},
						{ID: "n_order", Label: "订单服务", SubLabel: "Go / gRPC", Shape: "rounded", IconSemantic: "biz.order", GroupID: "g_biz", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_inv", Label: "库存与商品服务", SubLabel: "防超卖预扣", Shape: "rounded", IconSemantic: "biz.inventory", GroupID: "g_biz", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_redis", Label: "Redis Cluster", SubLabel: "热点缓存 / 分布式锁", Shape: "cylinder", IconSemantic: "cache.redis", GroupID: "g_data", LayerHint: 3, RoleTag: "cache", ReplicaHint: "cluster"},
						{ID: "n_mq", Label: "Kafka 队列", SubLabel: "异步削峰解耦", Shape: "rounded", IconSemantic: "mq.kafka", GroupID: "g_data", LayerHint: 3, RoleTag: "queue", ReplicaHint: "cluster"},
						{ID: "n_db", Label: "PostgreSQL 主从", SubLabel: "读写分离 / 分库分表", Shape: "cylinder", IconSemantic: "db.postgres", GroupID: "g_data", LayerHint: 3, RoleTag: "database", ReplicaHint: "ha"},
						{ID: "n_obs", Label: "可观测性平台", SubLabel: "Prometheus + Grafana", Shape: "rounded", IconSemantic: "obs.dashboard", LayerHint: 3, RoleTag: "monitoring", ReplicaHint: "ha"},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "n_client", Target: "n_lb", Label: "HTTPS", Kind: "sync"},
						{ID: "e2", Source: "n_lb", Target: "n_gw", Label: "转发", Kind: "sync"},
						{ID: "e3", Source: "n_gw", Target: "n_order", Label: "gRPC", Kind: "sync"},
						{ID: "e4", Source: "n_gw", Target: "n_inv", Label: "gRPC", Kind: "sync"},
						{ID: "e5", Source: "n_order", Target: "n_redis", Label: "Cache Aside", Kind: "data"},
						{ID: "e6", Source: "n_inv", Target: "n_redis", Label: "原子扣减", Kind: "data"},
						{ID: "e7", Source: "n_order", Target: "n_mq", Label: "OrderCreated", Kind: "async", Style: "dashed"},
						{ID: "e8", Source: "n_order", Target: "n_db", Label: "事务写入", Kind: "data"},
						{ID: "e9", Source: "n_gw", Target: "n_obs", Label: "Metrics / Trace", Kind: "async", Style: "dashed"},
					},
					Frames: []TopologyFrame{
						{ID: "f_edge", Title: "1. 接入网关与业务服务", Order: 1, MemberIDs: []string{"g_edge", "g_biz"}},
						{ID: "f_data", Title: "2. 缓存消息与高可用存储", Order: 2, MemberIDs: []string{"g_data", "n_obs"}},
					},
				}
			},
		},
		{
			id: "instant_messaging",
			keywords: map[string]int{
				"即时通讯": 10, "im": 9, "聊天": 9, "消息推送": 8, "websocket": 7, "长连接": 8,
				"chat": 8, "群聊": 8, "私聊": 7, "信令": 7,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "architecture", Title: "千万级长连接即时通讯（IM）架构",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_conn", Label: "长连接接入集群", Kind: "zone", Tone: "blue"},
						{ID: "g_logic", Label: "消息路由与会话域", Kind: "cluster", Tone: "purple"},
						{ID: "g_store", Label: "消息存储与离线推送", Kind: "zone", Tone: "green"},
					},
					Nodes: []TopologyNode{
						{ID: "n_cli", Label: "多端 IM 客户端", SubLabel: "WebSocket / QUIC", Shape: "rounded", IconSemantic: "client.mobile", GroupID: "g_conn", LayerHint: 0, RoleTag: "public_entry", ReplicaHint: "ha"},
						{ID: "n_comet", Label: "长连接接入网关", SubLabel: "单机 50W 连接 / 心跳保活", Shape: "hexagon", IconSemantic: "gateway.api", GroupID: "g_conn", LayerHint: 1, RoleTag: "gateway", ReplicaHint: "cluster"},
						{ID: "n_router", Label: "消息路由逻辑服务", SubLabel: "单聊/群聊写扩散", Shape: "rounded", IconSemantic: "compute.service", GroupID: "g_logic", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_push", Label: "离线推送 Worker", SubLabel: "APNs / FCM / 厂商通道", Shape: "rounded", IconSemantic: "biz.notification", GroupID: "g_logic", LayerHint: 2, RoleTag: "worker", ReplicaHint: "cluster"},
						{ID: "n_redis", Label: "Redis 在线路由表", SubLabel: "User -> Gateway 映射", Shape: "cylinder", IconSemantic: "cache.redis", GroupID: "g_store", LayerHint: 3, RoleTag: "cache", ReplicaHint: "cluster"},
						{ID: "n_mq", Label: "Kafka 消息总线", SubLabel: "按会话 ID 保序分区", Shape: "rounded", IconSemantic: "mq.kafka", GroupID: "g_store", LayerHint: 3, RoleTag: "queue", ReplicaHint: "cluster"},
						{ID: "n_db", Label: "历史消息分片库", SubLabel: "读扩散时间线存储", Shape: "cylinder", IconSemantic: "db.nosql", GroupID: "g_store", LayerHint: 3, RoleTag: "database", ReplicaHint: "cluster"},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "n_cli", Target: "n_comet", Label: "WSS 全双工", Kind: "sync", Bidirectional: true},
						{ID: "e2", Source: "n_comet", Target: "n_router", Label: "gRPC 上行", Kind: "sync"},
						{ID: "e3", Source: "n_router", Target: "n_redis", Label: "查询在线状态", Kind: "data"},
						{ID: "e4", Source: "n_router", Target: "n_mq", Label: "保序投递", Kind: "async", Style: "dashed"},
						{ID: "e5", Source: "n_mq", Target: "n_db", Label: "异步落盘", Kind: "data"},
						{ID: "e6", Source: "n_mq", Target: "n_push", Label: "离线触发", Kind: "async", Style: "dashed"},
					},
					Frames: []TopologyFrame{
						{ID: "f1", Title: "IM 长连接与消息投递全链路", Order: 1, MemberIDs: []string{"g_conn", "g_logic", "g_store"}},
					},
				}
			},
		},
		{
			id: "iot_platform",
			keywords: map[string]int{
				"物联网": 10, "iot": 10, "mqtt": 9, "边缘": 8, "传感器": 8, "设备接入": 9,
				"时序": 7, "车联网": 9, "工业": 6, "数采": 8,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "architecture", Title: "物联网（IoT）边缘采集与时序分析架构",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_edge", Label: "边缘端与设备接入层", Kind: "zone", Tone: "blue"},
						{ID: "g_stream", Label: "规则引擎与流计算层", Kind: "cluster", Tone: "amber"},
						{ID: "g_store", Label: "时序与数字孪生存储", Kind: "zone", Tone: "green"},
					},
					Nodes: []TopologyNode{
						{ID: "n_dev", Label: "智能终端 / 传感器", SubLabel: "MQTT / CoAP / TLS", Shape: "rounded", IconSemantic: "client.iot", GroupID: "g_edge", LayerHint: 0, RoleTag: "public_entry", ReplicaHint: "cluster"},
						{ID: "n_broker", Label: "MQTT Broker 集群", SubLabel: "设备鉴权 / 百万连接", Shape: "hexagon", IconSemantic: "gateway.api", GroupID: "g_edge", LayerHint: 1, RoleTag: "gateway", ReplicaHint: "cluster"},
						{ID: "n_rule", Label: "规则引擎与流计算", SubLabel: "Flink 异常检测 / 告警", Shape: "rounded", IconSemantic: "compute.service", GroupID: "g_stream", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_mq", Label: "Kafka 遥测数据流", SubLabel: "高吞吐削峰", Shape: "rounded", IconSemantic: "mq.kafka", GroupID: "g_stream", LayerHint: 2, RoleTag: "queue", ReplicaHint: "cluster"},
						{ID: "n_cache", Label: "Redis 设备影子", SubLabel: "最新状态快照", Shape: "cylinder", IconSemantic: "cache.redis", GroupID: "g_store", LayerHint: 3, RoleTag: "cache", ReplicaHint: "ha"},
						{ID: "n_tsdb", Label: "时序数据库 TSDB", SubLabel: "TDengine / TimescaleDB", Shape: "cylinder", IconSemantic: "db.timeseries", GroupID: "g_store", LayerHint: 3, RoleTag: "database", ReplicaHint: "cluster"},
						{ID: "n_obs", Label: "设备大屏与告警", SubLabel: "实时态势感知", Shape: "rounded", IconSemantic: "obs.dashboard", LayerHint: 3, RoleTag: "monitoring", ReplicaHint: "ha"},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "n_dev", Target: "n_broker", Label: "MQTTS", Kind: "sync"},
						{ID: "e2", Source: "n_broker", Target: "n_mq", Label: "Telemetry", Kind: "async", Style: "dashed"},
						{ID: "e3", Source: "n_mq", Target: "n_rule", Label: "流式消费", Kind: "async", Style: "dashed"},
						{ID: "e4", Source: "n_rule", Target: "n_cache", Label: "更新影子", Kind: "data"},
						{ID: "e5", Source: "n_rule", Target: "n_tsdb", Label: "批量写入", Kind: "data"},
						{ID: "e6", Source: "n_tsdb", Target: "n_obs", Label: "时序聚合查询", Kind: "data"},
					},
					Frames: []TopologyFrame{
						{ID: "f1", Title: "端-边-云全链路数采架构", Order: 1, MemberIDs: []string{"g_edge", "g_stream", "g_store"}},
					},
				}
			},
		},
		{
			id: "data_platform",
			keywords: map[string]int{
				"数据中台": 10, "数仓": 9, "湖仓": 9, "etl": 8, "bi": 7, "大数据": 8,
				"flink": 7, "spark": 7, "clickhouse": 7, "data lake": 9, "数据分析": 8,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "architecture", Title: "湖仓一体企业级数据中台架构",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_src", Label: "数据源与采集层", Kind: "zone", Tone: "blue"},
						{ID: "g_comp", Label: "批流一体计算引擎", Kind: "cluster", Tone: "amber"},
						{ID: "g_lake", Label: "分层湖仓存储 (ODS/DWD/ADS)", Kind: "zone", Tone: "green"},
						{ID: "g_app", Label: "数据服务与 BI 应用", Kind: "zone", Tone: "purple"},
					},
					Nodes: []TopologyNode{
						{ID: "n_cdc", Label: "业务库 CDC 采集", SubLabel: "Binlog / Debezium", Shape: "cylinder", IconSemantic: "db.relational", GroupID: "g_src", LayerHint: 0, RoleTag: "database", ReplicaHint: "ha"},
						{ID: "n_mq", Label: "Kafka 实时总线", SubLabel: "日志与变更流", Shape: "rounded", IconSemantic: "mq.kafka", GroupID: "g_src", LayerHint: 1, RoleTag: "queue", ReplicaHint: "cluster"},
						{ID: "n_etl", Label: "Flink / Spark 计算", SubLabel: "实时清洗 / 离线调度", Shape: "rounded", IconSemantic: "data.etl", GroupID: "g_comp", LayerHint: 2, RoleTag: "worker", ReplicaHint: "cluster"},
						{ID: "n_lake", Label: "Iceberg 数据湖", SubLabel: "ODS / DWD 明细层", Shape: "cylinder", IconSemantic: "data.lake", GroupID: "g_lake", LayerHint: 3, RoleTag: "database", ReplicaHint: "cluster"},
						{ID: "n_olap", Label: "ClickHouse OLAP", SubLabel: "ADS 亚秒级指标分析", Shape: "cylinder", IconSemantic: "db.warehouse", GroupID: "g_lake", LayerHint: 3, RoleTag: "database", ReplicaHint: "cluster"},
						{ID: "n_bi", Label: "统一指标 BI 看板", SubLabel: "自助报表 / 数据 API", Shape: "rounded", IconSemantic: "data.bi", GroupID: "g_app", LayerHint: 4, RoleTag: "service", ReplicaHint: "ha"},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "n_cdc", Target: "n_mq", Label: "CDC Stream", Kind: "async", Style: "dashed"},
						{ID: "e2", Source: "n_mq", Target: "n_etl", Label: "实时订阅", Kind: "async", Style: "dashed"},
						{ID: "e3", Source: "n_etl", Target: "n_lake", Label: "湖仓入库", Kind: "data"},
						{ID: "e4", Source: "n_lake", Target: "n_olap", Label: "指标聚合", Kind: "data"},
						{ID: "e5", Source: "n_olap", Target: "n_bi", Label: "SQL / API", Kind: "sync"},
					},
					Frames: []TopologyFrame{
						{ID: "f1", Title: "采集计算与湖仓消费全景", Order: 1, MemberIDs: []string{"g_src", "g_comp", "g_lake", "g_app"}},
					},
				}
			},
		},
		{
			id: "auth_sso",
			keywords: map[string]int{
				"登录": 9, "认证": 9, "鉴权": 8, "sso": 10, "oauth": 10, "oidc": 10,
				"jwt": 8, "rbac": 8, "权限": 7, "auth": 8, "单点登录": 10,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "architecture", Title: "零信任统一认证（SSO / OAuth2 / RBAC）架构",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_cli", Label: "客户端与接入层", Kind: "zone", Tone: "blue"},
						{ID: "g_iam", Label: "统一身份认证中心 (IAM)", Kind: "cluster", Tone: "purple"},
						{ID: "g_store", Label: "凭据与会话存储", Kind: "zone", Tone: "green"},
					},
					Nodes: []TopologyNode{
						{ID: "n_user", Label: "浏览器 / App 用户", SubLabel: "PKCE + MFA", Shape: "rounded", IconSemantic: "client.browser", GroupID: "g_cli", LayerHint: 0, RoleTag: "public_entry", ReplicaHint: "ha"},
						{ID: "n_gw", Label: "统一认证网关", SubLabel: "JWT 验签 / CSRF 防护", Shape: "hexagon", IconSemantic: "gateway.api", GroupID: "g_cli", LayerHint: 1, RoleTag: "gateway", ReplicaHint: "ha"},
						{ID: "n_idp", Label: "OIDC / OAuth2 IdP", SubLabel: "授权码签发 / 令牌轮换", Shape: "rounded", IconSemantic: "security.auth", GroupID: "g_iam", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_rbac", Label: "RBAC 权限决策引擎", SubLabel: "租户隔离 / Scope 交集", Shape: "rounded", IconSemantic: "security.iam", GroupID: "g_iam", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_redis", Label: "Redis 会话与黑名单", SubLabel: "Session / Refresh 撤销", Shape: "cylinder", IconSemantic: "cache.redis", GroupID: "g_store", LayerHint: 3, RoleTag: "cache", ReplicaHint: "ha"},
						{ID: "n_db", Label: "身份目录与审计库", SubLabel: "Argon2id / 不可变审计链", Shape: "cylinder", IconSemantic: "db.postgres", GroupID: "g_store", LayerHint: 3, RoleTag: "database", ReplicaHint: "ha"},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "n_user", Target: "n_gw", Label: "HTTPS / PKCE", Kind: "sync"},
						{ID: "e2", Source: "n_gw", Target: "n_idp", Label: "登录鉴权", Kind: "sync"},
						{ID: "e3", Source: "n_gw", Target: "n_rbac", Label: "策略校验", Kind: "sync"},
						{ID: "e4", Source: "n_idp", Target: "n_redis", Label: "会话缓存", Kind: "data"},
						{ID: "e5", Source: "n_idp", Target: "n_db", Label: "凭据核验", Kind: "data"},
						{ID: "e6", Source: "n_rbac", Target: "n_db", Label: "策略加载", Kind: "data"},
					},
				}
			},
		},
		{
			id: "approval_workflow",
			keywords: map[string]int{
				"审批": 10, "工作流": 9, "流程": 6, "请假": 8, "报销": 8, "工单": 8,
				"approval": 10, "workflow": 9, "swimlane": 8, "泳道": 8, "oa": 7,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "swimlane", Title: "企业多级审批工作流（跨角色泳道）",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_apply", Label: "发起人泳道", Kind: "swimlane", Tone: "blue"},
						{ID: "g_mgr", Label: "部门主管审批", Kind: "swimlane", Tone: "amber"},
						{ID: "g_fin", Label: "财务与归档泳道", Kind: "swimlane", Tone: "green"},
					},
					Nodes: []TopologyNode{
						{ID: "n_start", Label: "提交申请单", SubLabel: "表单校验与附件上传", Shape: "rounded", IconSemantic: "biz.document", GroupID: "g_apply", LayerHint: 0},
						{ID: "n_revise", Label: "退回修改补正", SubLabel: "保留历史批注", Shape: "rounded", IconSemantic: "biz.document", GroupID: "g_apply", LayerHint: 2},
						{ID: "n_mgr", Label: "主管初审判断", SubLabel: "业务合规性核查", Shape: "diamond", IconSemantic: "biz.approval", GroupID: "g_mgr", LayerHint: 1},
						{ID: "n_amt", Label: "金额 > 1万元？", SubLabel: "自动条件路由", Shape: "diamond", IconSemantic: "biz.approval", GroupID: "g_mgr", LayerHint: 2},
						{ID: "n_fin", Label: "财务复核打款", SubLabel: "ERP 自动制单", Shape: "rounded", IconSemantic: "biz.payment", GroupID: "g_fin", LayerHint: 3},
						{ID: "n_done", Label: "归档与通知", SubLabel: "生成电子凭证", Shape: "rounded", IconSemantic: "biz.notification", GroupID: "g_fin", LayerHint: 4},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "n_start", Target: "n_mgr", Label: "提交审批", Kind: "sync"},
						{ID: "e2", Source: "n_mgr", Target: "n_revise", Label: "驳回", Kind: "async", Style: "dashed"},
						{ID: "e3", Source: "n_revise", Target: "n_mgr", Label: "重新提交", Kind: "sync"},
						{ID: "e4", Source: "n_mgr", Target: "n_amt", Label: "通过", Kind: "sync"},
						{ID: "e5", Source: "n_amt", Target: "n_fin", Label: "是（需复核）", Kind: "sync"},
						{ID: "e6", Source: "n_amt", Target: "n_done", Label: "否（自动通过）", Kind: "async", Style: "dashed"},
						{ID: "e7", Source: "n_fin", Target: "n_done", Label: "付款完成", Kind: "sync"},
					},
				}
			},
		},
		{
			id: "database_er",
			keywords: map[string]int{
				"er": 9, "表结构": 9, "数据模型": 9, "实体关系": 10, "数据库设计": 9, "schema": 7,
				"ddl": 7, "主外键": 8, "database er": 10,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "er", Title: "核心电商交易数据库 ER 模型",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_usr", Label: "用户域", Kind: "zone", Tone: "blue"},
						{ID: "g_ord", Label: "交易订单域", Kind: "zone", Tone: "green"},
					},
					Nodes: []TopologyNode{
						{
							ID: "t_users", Label: "usr_accounts", Shape: "er_entity", IconSemantic: "db.postgres", GroupID: "g_usr", LayerHint: 0,
							ERFields: []ERField{
								{Name: "id", DataType: "VARCHAR(32)", PK: true},
								{Name: "email", DataType: "VARCHAR(128)"},
								{Name: "status", DataType: "VARCHAR(16)"},
								{Name: "created_at", DataType: "BIGINT"},
							},
						},
						{
							ID: "t_orders", Label: "ord_orders", Shape: "er_entity", IconSemantic: "db.postgres", GroupID: "g_ord", LayerHint: 1,
							ERFields: []ERField{
								{Name: "id", DataType: "VARCHAR(32)", PK: true},
								{Name: "user_id", DataType: "VARCHAR(32)", FK: true},
								{Name: "total_cents", DataType: "BIGINT"},
								{Name: "state", DataType: "VARCHAR(24)"},
							},
						},
						{
							ID: "t_items", Label: "ord_items", Shape: "er_entity", IconSemantic: "db.postgres", GroupID: "g_ord", LayerHint: 2,
							ERFields: []ERField{
								{Name: "id", DataType: "VARCHAR(32)", PK: true},
								{Name: "order_id", DataType: "VARCHAR(32)", FK: true},
								{Name: "sku_id", DataType: "VARCHAR(32)", FK: true},
								{Name: "qty", DataType: "INTEGER"},
							},
						},
						{
							ID: "t_pay", Label: "pay_records", Shape: "er_entity", IconSemantic: "db.postgres", GroupID: "g_ord", LayerHint: 2,
							ERFields: []ERField{
								{Name: "id", DataType: "VARCHAR(32)", PK: true},
								{Name: "order_id", DataType: "VARCHAR(32)", FK: true},
								{Name: "channel", DataType: "VARCHAR(32)"},
								{Name: "paid_at", DataType: "BIGINT"},
							},
						},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "t_users", Target: "t_orders", Label: "1:N 下单", Kind: "er_1_n"},
						{ID: "e2", Source: "t_orders", Target: "t_items", Label: "1:N 明细", Kind: "er_1_n"},
						{ID: "e3", Source: "t_orders", Target: "t_pay", Label: "1:1 支付", Kind: "er_1_1"},
					},
				}
			},
		},
		{
			id: "saas_wireframe",
			keywords: map[string]int{
				"原型": 10, "线框": 10, "wireframe": 10, "页面": 7, "后台管理": 8, "saas 原型": 10,
				"dashboard": 7, "表单": 7, "控制台": 7, "ui": 6,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "wireframe", Title: "SaaS 控制台交互线框原型",
					Direction: "TB", RenderStyle: "sketch",
					Groups: []TopologyGroup{
						{ID: "g_nav", Label: "顶部导航与指标概览", Kind: "boundary", Tone: "blue"},
						{ID: "g_main", Label: "主工作区与明细列表", Kind: "boundary", Tone: "slate"},
					},
					Nodes: []TopologyNode{
						{ID: "w_kpi1", Label: "活跃租户 KPI 卡片", SubLabel: "1,284 (+14.2%)", Shape: "wireframe_card", IconSemantic: "obs.dashboard", GroupID: "g_nav", LayerHint: 0},
						{ID: "w_kpi2", Label: "AI 调用额度卡片", SubLabel: "84.5% 健康", Shape: "wireframe_card", IconSemantic: "obs.metrics", GroupID: "g_nav", LayerHint: 0},
						{ID: "w_filter", Label: "筛选与新建操作栏", SubLabel: "搜索 / 状态过滤 / +新建", Shape: "wireframe_card", IconSemantic: "client.browser", GroupID: "g_main", LayerHint: 1},
						{ID: "w_table", Label: "租户与工作空间表格", SubLabel: "名称 | 套餐 | 成员数 | 操作", Shape: "wireframe_table", IconSemantic: "biz.document", GroupID: "g_main", LayerHint: 2},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "w_kpi1", Target: "w_filter", Label: "下钻筛选", Kind: "dependency", Style: "dashed"},
						{ID: "e2", Source: "w_filter", Target: "w_table", Label: "实时过滤", Kind: "sync"},
					},
				}
			},
		},
		{
			id: "k8s_cloud_native",
			keywords: map[string]int{
				"k8s": 10, "kubernetes": 10, "云原生": 10, "容器": 8, "pod": 8, "ingress": 8,
				"helm": 7, "istio": 7, "service mesh": 8, "部署": 5,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "architecture", Title: "Kubernetes 云原生生产集群架构",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_ing", Label: "Ingress 流量入口", Kind: "zone", Tone: "blue"},
						{ID: "g_ns", Label: "K8s Production Namespace", Kind: "cluster", Tone: "purple"},
						{ID: "g_state", Label: "有状态存储与监控", Kind: "zone", Tone: "green"},
					},
					Nodes: []TopologyNode{
						{ID: "n_ext", Label: "外部 HTTPS 流量", SubLabel: "DNS + TLS 1.3", Shape: "rounded", IconSemantic: "client.browser", GroupID: "g_ing", LayerHint: 0, RoleTag: "public_entry", ReplicaHint: "ha"},
						{ID: "n_ing", Label: "Ingress Controller", SubLabel: "Nginx / Envoy 限流鉴权", Shape: "hexagon", IconSemantic: "k8s.ing", GroupID: "g_ing", LayerHint: 1, RoleTag: "gateway", ReplicaHint: "ha"},
						{ID: "n_svc", Label: "Core Service", SubLabel: "ClusterIP / HPA", Shape: "rounded", IconSemantic: "k8s.svc", GroupID: "g_ns", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_pod", Label: "App Deployment Pods", SubLabel: "3~12 副本滚动发布", Shape: "rounded", IconSemantic: "k8s.pod", GroupID: "g_ns", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_sts", Label: "PostgreSQL StatefulSet", SubLabel: "PVC 持久卷主从", Shape: "cylinder", IconSemantic: "k8s.sts", GroupID: "g_state", LayerHint: 3, RoleTag: "database", ReplicaHint: "ha"},
						{ID: "n_prom", Label: "Prometheus + Grafana", SubLabel: "Pod 指标与告警", Shape: "rounded", IconSemantic: "obs.metrics", GroupID: "g_state", LayerHint: 3, RoleTag: "monitoring", ReplicaHint: "ha"},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "n_ext", Target: "n_ing", Label: "HTTPS", Kind: "sync"},
						{ID: "e2", Source: "n_ing", Target: "n_svc", Label: "HTTP/2", Kind: "sync"},
						{ID: "e3", Source: "n_svc", Target: "n_pod", Label: "LoadBalance", Kind: "sync"},
						{ID: "e4", Source: "n_pod", Target: "n_sts", Label: "SQL", Kind: "data"},
						{ID: "e5", Source: "n_pod", Target: "n_prom", Label: "/metrics", Kind: "async", Style: "dashed"},
					},
				}
			},
		},
		{
			id: "cicd_devops",
			keywords: map[string]int{
				"ci/cd": 10, "cicd": 10, "devops": 10, "流水线": 9, "发布": 7, "构建": 7,
				"github actions": 8, "gitlab": 8, "jenkins": 8, "灰度": 7,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "flowchart", Title: "云原生 CI/CD 自动化研发发布流水线",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_ci", Label: "持续集成 (CI)", Kind: "zone", Tone: "blue"},
						{ID: "g_cd", Label: "持续交付与灰度 (CD)", Kind: "zone", Tone: "green"},
					},
					Nodes: []TopologyNode{
						{ID: "n_git", Label: "Git 代码仓库", SubLabel: "PR / 分支保护", Shape: "rounded", IconSemantic: "devops.git", GroupID: "g_ci", LayerHint: 0},
						{ID: "n_ci", Label: "构建与单测扫描", SubLabel: "Go Test + SAST 安全门禁", Shape: "rounded", IconSemantic: "devops.ci", GroupID: "g_ci", LayerHint: 1},
						{ID: "n_reg", Label: "OCI 制品镜像库", SubLabel: "SBOM + 镜像签名", Shape: "cylinder", IconSemantic: "devops.registry", GroupID: "g_ci", LayerHint: 2},
						{ID: "n_cd", Label: "ArgoCD 灰度发布", SubLabel: "Canary 10% -> 100%", Shape: "rounded", IconSemantic: "devops.cd", GroupID: "g_cd", LayerHint: 3},
						{ID: "n_mon", Label: "发布健康观测", SubLabel: "异常自动回滚", Shape: "rounded", IconSemantic: "obs.alert", GroupID: "g_cd", LayerHint: 4, RoleTag: "monitoring"},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "n_git", Target: "n_ci", Label: "Webhook 触发", Kind: "sync"},
						{ID: "e2", Source: "n_ci", Target: "n_reg", Label: "Push Image", Kind: "data"},
						{ID: "e3", Source: "n_reg", Target: "n_cd", Label: "拉取同步", Kind: "async", Style: "dashed"},
						{ID: "e4", Source: "n_cd", Target: "n_mon", Label: "SLO 验收", Kind: "sync"},
					},
				}
			},
		},
		{
			id: "saas_multitenant",
			keywords: map[string]int{
				"saas": 9, "多租户": 10, "租户隔离": 10, "multi-tenant": 10, "b2b": 7, "企业级": 6,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "architecture", Title: "多租户 SaaS 隔离与计费架构",
					Direction: "LR", RenderStyle: "formal",
					Groups: []TopologyGroup{
						{ID: "g_edge", Label: "租户域名与接入层", Kind: "zone", Tone: "blue"},
						{ID: "g_app", Label: "租户上下文与计费域", Kind: "cluster", Tone: "purple"},
						{ID: "g_data", Label: "租户隔离数据层", Kind: "zone", Tone: "green"},
					},
					Nodes: []TopologyNode{
						{ID: "n_cli", Label: "多租户 Web 入口", SubLabel: "自定义域名 / SSO", Shape: "rounded", IconSemantic: "client.browser", GroupID: "g_edge", LayerHint: 0, RoleTag: "public_entry", ReplicaHint: "ha"},
						{ID: "n_gw", Label: "租户路由网关", SubLabel: "TenantID 注入 / 限流鉴权", Shape: "hexagon", IconSemantic: "gateway.api", GroupID: "g_edge", LayerHint: 1, RoleTag: "gateway", ReplicaHint: "ha"},
						{ID: "n_app", Label: "核心 SaaS 业务集群", SubLabel: "上下文隔离 / 配额拦截", Shape: "rounded", IconSemantic: "compute.service", GroupID: "g_app", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
						{ID: "n_bill", Label: "计量计费与配额中心", SubLabel: "Seats / AI Credits", Shape: "rounded", IconSemantic: "biz.payment", GroupID: "g_app", LayerHint: 2, RoleTag: "service", ReplicaHint: "ha"},
						{ID: "n_redis", Label: "Redis 租户命名空间", SubLabel: "tnt:{id}:* 隔离", Shape: "cylinder", IconSemantic: "cache.redis", GroupID: "g_data", LayerHint: 3, RoleTag: "cache", ReplicaHint: "ha"},
						{ID: "n_db", Label: "PostgreSQL RLS 主库", SubLabel: "行级租户安全策略", Shape: "cylinder", IconSemantic: "db.postgres", GroupID: "g_data", LayerHint: 3, RoleTag: "database", ReplicaHint: "ha"},
					},
					Edges: []TopologyEdge{
						{ID: "e1", Source: "n_cli", Target: "n_gw", Label: "HTTPS", Kind: "sync"},
						{ID: "e2", Source: "n_gw", Target: "n_app", Label: "TenantContext", Kind: "sync"},
						{ID: "e3", Source: "n_app", Target: "n_bill", Label: "配额扣减", Kind: "sync"},
						{ID: "e4", Source: "n_app", Target: "n_redis", Label: "缓存读写", Kind: "data"},
						{ID: "e5", Source: "n_app", Target: "n_db", Label: "RLS 查询", Kind: "data"},
					},
				}
			},
		},
		{
			id: "product_mindmap",
			keywords: map[string]int{
				"思维导图": 16, "脑图": 16, "mindmap": 16, "mind map": 16, "xmind": 12, "头脑风暴": 10, "脑暴": 10, "知识体系": 8, "知识图谱": 7, "大纲": 7,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				return buildPromptAwareMindmapTopology(prompt)
			},
		},
		{
			id: "api_sequence",
			keywords: map[string]int{
				"时序图": 12, "顺序图": 12, "sequence": 12, "交互时序": 10, "调用时序": 10, "握手流程": 8,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				title := SanitizePlainText(prompt, 48)
				if title == "" {
					title = "核心业务接口调用时序图"
				}
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "sequence", Title: title,
					Direction: "LR", RenderStyle: "formal",
					Nodes: []TopologyNode{
						{ID: "p_client", Label: "Web / App 客户端", IconSemantic: "client.browser", RoleTag: "public_entry", Tone: "blue"},
						{ID: "p_gw", Label: "API 网关", IconSemantic: "gateway.api", RoleTag: "gateway", Tone: "purple"},
						{ID: "p_svc", Label: "业务编排服务", IconSemantic: "compute.service", RoleTag: "service", Tone: "indigo"},
						{ID: "p_db", Label: "数据库 / 缓存", IconSemantic: "db.postgres", RoleTag: "database", Tone: "green"},
					},
					Edges: []TopologyEdge{
						{ID: "s1", Source: "p_client", Target: "p_gw", Label: "HTTPS 请求 + JWT", Kind: "sync"},
						{ID: "s2", Source: "p_gw", Target: "p_svc", Label: "鉴权通过 / 转发 RPC", Kind: "sync"},
						{ID: "s3", Source: "p_svc", Target: "p_db", Label: "事务写入 / 缓存更新", Kind: "data"},
						{ID: "s4", Source: "p_db", Target: "p_svc", Label: "返回提交结果", Kind: "async", Style: "dashed"},
						{ID: "s5", Source: "p_svc", Target: "p_gw", Label: "响应业务数据", Kind: "async", Style: "dashed"},
						{ID: "s6", Source: "p_gw", Target: "p_client", Label: "200 OK JSON", Kind: "async", Style: "dashed"},
					},
				}
			},
		},
		{
			id: "domain_uml",
			keywords: map[string]int{
				"类图": 12, "uml": 12, "class diagram": 12, "领域模型": 9, "对象模型": 9, "ddd": 8,
			},
			build: func(prompt string) *SemanticTopologyV1 {
				title := SanitizePlainText(prompt, 48)
				if title == "" {
					title = "领域驱动设计（UML 类图）"
				}
				return &SemanticTopologyV1{
					SchemaVersion: "1.0", DiagramKind: "uml", Title: title,
					Direction: "LR", RenderStyle: "formal",
					Nodes: []TopologyNode{
						{ID: "c_order", Label: "Order", SubLabel: "- id: string; - status: OrderStatus; + submit(): error; + cancel(): error", Shape: "uml_class", Tone: "indigo"},
						{ID: "c_item", Label: "OrderItem", SubLabel: "- skuId: string; - qty: int; - priceCents: int64; + subtotal(): int64", Shape: "uml_class", Tone: "blue"},
						{ID: "c_pay", Label: "PaymentGateway", SubLabel: "<<interface>>; + charge(orderId, cents): Receipt; + refund(txId): error", Shape: "uml_class", Tone: "green"},
					},
					Edges: []TopologyEdge{
						{ID: "u1", Source: "c_order", Target: "c_item", Label: "1..* 组合", Kind: "sync"},
						{ID: "u2", Source: "c_order", Target: "c_pay", Label: "依赖支付接口", Kind: "dependency", Style: "dashed"},
					},
				}
			},
		},
	}
}

func buildPromptAwareMindmapTopology(prompt string) *SemanticTopologyV1 {
	cleanPrompt := SanitizePlainText(prompt, 512)
	rootTitle, topics := parseMindmapPromptRootAndTopics(cleanPrompt)
	if rootTitle == "" {
		rootTitle = "产品与技术规划全景"
	}

	if len(topics) >= 2 {
		isEn := isMostlyASCII(cleanPrompt)
		nodes := make([]TopologyNode, 0, 1+len(topics)*4)
		edges := make([]TopologyEdge, 0, len(topics)*4)
		nodes = append(nodes, TopologyNode{ID: "m_root", Label: rootTitle})
		edgeSeq := 1
		for i, topic := range topics {
			bid := fmt.Sprintf("m_b%d", i+1)
			nodes = append(nodes, TopologyNode{ID: bid, Label: topic})
			edges = append(edges, TopologyEdge{ID: fmt.Sprintf("me%d", edgeSeq), Source: "m_root", Target: bid})
			edgeSeq++

			subs := inferMindmapSubtopics(topic, isEn)
			for j, sub := range subs {
				sid := fmt.Sprintf("m_b%d_%d", i+1, j+1)
				nodes = append(nodes, TopologyNode{ID: sid, Label: sub})
				edges = append(edges, TopologyEdge{ID: fmt.Sprintf("me%d", edgeSeq), Source: bid, Target: sid})
				edgeSeq++
			}
		}
		return &SemanticTopologyV1{
			SchemaVersion: "1.0", DiagramKind: "mindmap", Title: rootTitle,
			Direction: "LR", RenderStyle: "formal",
			Nodes: nodes,
			Edges: edges,
		}
	}

	return &SemanticTopologyV1{
		SchemaVersion: "1.0", DiagramKind: "mindmap", Title: rootTitle,
		Direction: "LR", RenderStyle: "formal",
		Nodes: []TopologyNode{
			{ID: "m_root", Label: rootTitle},
			{ID: "m_b1", Label: "核心目标与定位"},
			{ID: "m_b1_1", Label: "用户核心痛点"},
			{ID: "m_b1_2", Label: "差异化价值主张"},
			{ID: "m_b2", Label: "功能架构拆解"},
			{ID: "m_b2_1", Label: "核心工作流引擎"},
			{ID: "m_b2_2", Label: "AI 辅助与自动化"},
			{ID: "m_b3", Label: "技术选型与质量"},
			{ID: "m_b3_1", Label: "高可用与安全合规"},
			{ID: "m_b3_2", Label: "性能指标与可观测"},
			{ID: "m_b4", Label: "里程碑与交付"},
			{ID: "m_b4_1", Label: "MVP 验收清单"},
			{ID: "m_b4_2", Label: "灰度发布与复盘"},
		},
		Edges: []TopologyEdge{
			{ID: "me1", Source: "m_root", Target: "m_b1"},
			{ID: "me2", Source: "m_b1", Target: "m_b1_1"},
			{ID: "me3", Source: "m_b1", Target: "m_b1_2"},
			{ID: "me4", Source: "m_root", Target: "m_b2"},
			{ID: "me5", Source: "m_b2", Target: "m_b2_1"},
			{ID: "me6", Source: "m_b2", Target: "m_b2_2"},
			{ID: "me7", Source: "m_root", Target: "m_b3"},
			{ID: "me8", Source: "m_b3", Target: "m_b3_1"},
			{ID: "me9", Source: "m_b3", Target: "m_b3_2"},
			{ID: "me10", Source: "m_root", Target: "m_b4"},
			{ID: "me11", Source: "m_b4", Target: "m_b4_1"},
			{ID: "me12", Source: "m_b4", Target: "m_b4_2"},
		},
	}
}

func parseMindmapPromptRootAndTopics(prompt string) (string, []string) {
	if prompt == "" {
		return "", nil
	}
	// ASCII-only folding keeps byte offsets aligned with prompt (unicode ToLower can change
	// UTF-8 lengths, e.g. "Ⱥ" grows 2->3 bytes, which would misalign or overflow the slices below).
	lower := asciiLower(prompt)

	// Locate earliest explicit topic introducer in Chinese or English
	type introducer struct {
		token string
		ascii bool
	}
	introducers := []introducer{
		{token: "包含"}, {token: "涵盖"}, {token: "包括"}, {token: "分为"}, {token: "涉及"}, {token: "围绕"},
		{token: "including", ascii: true}, {token: "covering", ascii: true}, {token: "featuring", ascii: true},
		{token: "consisting of", ascii: true}, {token: "with topics", ascii: true},
	}

	bestIdx := -1
	bestLen := 0
	for _, intr := range introducers {
		idx := strings.Index(lower, intr.token)
		if idx < 0 {
			continue
		}
		if intr.ascii {
			if idx > 0 && isASCIIAlphaNumByte(lower[idx-1]) {
				continue
			}
			end := idx + len(intr.token)
			if end < len(lower) && isASCIIAlphaNumByte(lower[end]) {
				continue
			}
		}
		if bestIdx < 0 || idx < bestIdx {
			bestIdx = idx
			bestLen = len(intr.token)
		}
	}

	var rawRoot, rawList string
	if bestIdx >= 0 {
		rawRoot = prompt[:bestIdx]
		rawList = prompt[bestIdx+bestLen:]
	} else {
		// Fallback: colon-delimited title + topic list ("前端工程化：构建、规范、测试、部署")
		colonIdx := strings.Index(prompt, "：")
		colonLen := len("：")
		if c2 := strings.IndexByte(prompt, ':'); c2 >= 0 && (colonIdx < 0 || c2 < colonIdx) {
			colonIdx = c2
			colonLen = 1
		}
		if colonIdx > 0 {
			candList := prompt[colonIdx+colonLen:]
			if candTopics := splitMindmapTopics(candList); len(candTopics) >= 2 {
				rawRoot = prompt[:colonIdx]
				rawList = candList
			}
		}
	}

	var topics []string
	if rawList != "" {
		topics = splitMindmapTopics(rawList)
	}
	if len(topics) < 2 {
		return cleanMindmapRootTitle(prompt), nil
	}

	root := cleanMindmapRootTitle(rawRoot)
	if root == "" {
		root = cleanMindmapRootTitle(prompt)
	}
	return root, topics
}

func cleanMindmapRootTitle(raw string) string {
	s := strings.TrimSpace(raw)
	// Strip leading Chinese/English imperative request prefixes
	prefixes := []string{
		"请帮我生成一个", "请帮我生成一份", "请帮我生成", "请帮我画一个", "请帮我绘制",
		"帮我生成一个", "帮我生成一份", "帮我生成", "帮我画一个", "帮我绘制", "帮我设计",
		"请生成一个", "请生成一份", "请生成", "请画一个", "请绘制", "请设计",
		"生成一个", "生成一份", "生成", "画一个", "画一份", "绘制一个", "绘制", "设计一个", "设计", "做一个",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			rest := strings.TrimSpace(strings.TrimPrefix(s, p))
			if rest != "" {
				s = rest
				break
			}
		}
	}
	lowerS := asciiLower(s)
	enPrefixes := []string{"please generate a ", "please create a ", "generate a ", "create a ", "draw a ", "build a ", "make a "}
	for _, p := range enPrefixes {
		if strings.HasPrefix(lowerS, p) {
			rest := strings.TrimSpace(s[len(p):])
			if rest != "" {
				s = rest
				break
			}
		}
	}
	s = strings.TrimRight(s, " ，,:：;；。！？!?.、-—")
	s = strings.TrimLeft(s, " ，,:：;；。！？!?.、-—")
	return truncateTitleNoMidWord(s, 36)
}

func truncateTitleNoMidWord(s string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(s))
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return string(runes)
	}
	cut := maxRunes
	// Avoid cutting in the middle of an ASCII identifier/word
	if cut < len(runes) && isASCIIWordRune(runes[cut-1]) && isASCIIWordRune(runes[cut]) {
		for cut > 0 && isASCIIWordRune(runes[cut-1]) {
			cut--
		}
		if cut == 0 {
			cut = maxRunes
		}
	}
	return strings.TrimRight(string(runes[:cut]), " ，,:：;；。、-—")
}

func splitMindmapTopics(raw string) []string {
	s := strings.TrimSpace(raw)
	s = strings.TrimLeft(s, " ：:,，;；-—")
	// Stop at sentence-ending punctuation if extra trailing instructions follow
	if idx := strings.IndexAny(s, "。！？\n"); idx > 0 {
		// If newlines are used as bullet separators, don't cut at '\n'
		if s[idx] != '\n' {
			s = s[:idx]
		}
	}
	// Strip common trailing filler suffixes
	s = strings.TrimSpace(s)
	for _, suf := range []string{"等核心模块", "等主要模块", "等关键维度", "等核心维度", "等方面内容", "等维度", "等内容", "等方面", "等模块", "等主题", "等部分", "等要点", "等", "etc.", "etc"} {
		if strings.HasSuffix(asciiLower(s), suf) {
			s = strings.TrimSpace(s[:len(s)-len(suf)])
			break
		}
	}

	// Primary split on 、 ， , / ; ； \n (NOT "与"/"和" so topics like "锁与事务" stay intact!)
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '、' || r == '，' || r == ',' || r == '/' || r == '；' || r == ';' || r == '\n'
	})
	// Handle trailing " and " or "以及" inside the last segment
	expanded := make([]string, 0, len(parts)+2)
	for _, p := range parts {
		if strings.Contains(p, "以及") {
			expanded = append(expanded, strings.Split(p, "以及")...)
		} else if idx := strings.Index(asciiLower(p), " and "); idx > 0 {
			expanded = append(expanded, p[:idx], p[idx+5:])
		} else {
			expanded = append(expanded, p)
		}
	}

	seen := make(map[string]bool, len(expanded))
	out := make([]string, 0, len(expanded))
	for _, item := range expanded {
		t := strings.TrimSpace(item)
		// Strip leading list markers like "1.", "1、", "-", "•"
		t = strings.TrimLeft(t, "•-*· ")
		for len(t) >= 2 && t[0] >= '0' && t[0] <= '9' {
			if t[1] == '.' || t[1] == ')' || t[1] == ' ' {
				t = strings.TrimSpace(t[2:])
				break
			}
			if strings.HasPrefix(t[1:], "、") {
				t = strings.TrimSpace(t[1+len("、"):])
				break
			}
			break
		}
		t = strings.Trim(t, " ，,:：;；。！？!?.、\"'「」《》")
		t = truncateTitleNoMidWord(t, 32)
		if t == "" {
			continue
		}
		lk := strings.ToLower(t)
		if seen[lk] {
			continue
		}
		seen[lk] = true
		out = append(out, t)
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func inferMindmapSubtopics(topic string, isEnglish bool) []string {
	lt := strings.ToLower(topic)
	switch {
	case strings.Contains(lt, "索引") || strings.Contains(lt, "index"):
		if isEnglish {
			return []string{"B+Tree & Covering Index", "Leftmost Prefix Rule", "EXPLAIN & Cardinality"}
		}
		return []string{"B+Tree 聚簇与覆盖索引", "联合索引最左前缀", "慢查询 EXPLAIN 分析"}
	case strings.Contains(lt, "sql") || strings.Contains(lt, "改写") || strings.Contains(lt, "查询") || strings.Contains(lt, "query"):
		if isEnglish {
			return []string{"Avoid Full Table Scan", "Deep Pagination & JOIN", "Execution Plan Tuning"}
		}
		return []string{"避免全表扫描与回表", "深分页与 JOIN 优化", "执行计划与索引下推"}
	case strings.Contains(lt, "锁") || strings.Contains(lt, "事务") || strings.Contains(lt, "mvcc") || strings.Contains(lt, "lock") || strings.Contains(lt, "transaction"):
		if isEnglish {
			return []string{"MVCC & Isolation Levels", "Row / Gap / Next-Key Locks", "Deadlock Diagnostics"}
		}
		return []string{"MVCC 与隔离级别", "行锁 / 间隙锁 / 临键锁", "死锁排查与长事务治理"}
	case strings.Contains(lt, "分库") || strings.Contains(lt, "分表") || strings.Contains(lt, "读写分离") || strings.Contains(lt, "sharding") || strings.Contains(lt, "集群") || strings.Contains(lt, "高可用") || strings.Contains(lt, "架构"):
		if isEnglish {
			return []string{"Read/Write Splitting", "Sharding Key & Routing", "HA Failover & Capacity"}
		}
		return []string{"读写分离与主从复制", "分片键设计与路由策略", "高可用切换与容量规划"}
	case strings.Contains(lt, "缓存") || strings.Contains(lt, "redis") || strings.Contains(lt, "cache"):
		if isEnglish {
			return []string{"Penetration & Avalanche", "Eviction & Persistence", "Hot Key Governance"}
		}
		return []string{"穿透 / 击穿 / 雪崩防护", "淘汰策略与持久化", "热点 Key 与一致性"}
	case strings.Contains(lt, "安全") || strings.Contains(lt, "权限") || strings.Contains(lt, "认证") || strings.Contains(lt, "auth") || strings.Contains(lt, "security"):
		if isEnglish {
			return []string{"AuthN & RBAC AuthZ", "Encryption & PII Masking", "Audit & Rate Limiting"}
		}
		return []string{"身份认证与 RBAC 授权", "传输加密与数据脱敏", "审计日志与风控限流"}
	case strings.Contains(lt, "监控") || strings.Contains(lt, "可观测") || strings.Contains(lt, "日志") || strings.Contains(lt, "告警") || strings.Contains(lt, "metric") || strings.Contains(lt, "tracing") || strings.Contains(lt, "logging") || strings.Contains(lt, "alert"):
		if isEnglish {
			return []string{"Golden Signals & Metrics", "Distributed Tracing", "Alert Routing & SLOs"}
		}
		return []string{"黄金四信号与指标采集", "链路追踪与日志关联", "分级告警与 SLO 巡检"}
	case strings.Contains(lt, "部署") || strings.Contains(lt, "发布") || strings.Contains(lt, "ci") || strings.Contains(lt, "cd") || strings.Contains(lt, "devops") || strings.Contains(lt, "k8s") || strings.Contains(lt, "kubernetes"):
		if isEnglish {
			return []string{"CI/CD Automation", "Canary & Blue-Green", "Autoscaling & Rollback"}
		}
		return []string{"自动化构建与流水线", "蓝绿与金丝雀灰度发布", "弹性伸缩与快速回滚"}
	case strings.Contains(lt, "测试") || strings.Contains(lt, "质量") || strings.Contains(lt, "test") || strings.Contains(lt, "qa"):
		if isEnglish {
			return []string{"Unit & Integration Tests", "Load & Chaos Testing", "Release Quality Gates"}
		}
		return []string{"单元与集成测试覆盖", "压测基线与混沌演练", "缺陷分级与质量门禁"}
	case strings.Contains(lt, "网络") || strings.Contains(lt, "网关") || strings.Contains(lt, "network") || strings.Contains(lt, "gateway"):
		if isEnglish {
			return []string{"Routing & Load Balancing", "Circuit Breaker & Retry", "TLS & Zero-Trust Mesh"}
		}
		return []string{"流量路由与负载均衡", "熔断限流与超时重试", "TLS 加密与零信任隔离"}
	case strings.Contains(lt, "存储") || strings.Contains(lt, "数据") || strings.Contains(lt, "storage") || strings.Contains(lt, "data"):
		if isEnglish {
			return []string{"Data Modeling & Schema", "Tiered Storage & TTL", "Backup & Consistency"}
		}
		return []string{"数据建模与规范约束", "冷热分层与归档策略", "备份恢复与一致性保障"}
	case strings.Contains(lt, "ai") || strings.Contains(lt, "模型") || strings.Contains(lt, "llm") || strings.Contains(lt, "rag") || strings.Contains(lt, "agent"):
		if isEnglish {
			return []string{"Prompt & Context Design", "Retrieval & Grounding", "Evals & Safety Guardrails"}
		}
		return []string{"Prompt 与上下文编排", "知识检索与向量召回", "效果评估与安全护栏"}
	default:
		if isEnglish {
			return []string{"Core Mechanisms", "Best Practices", "Pitfalls & Diagnostics"}
		}
		return []string{"核心原理与关键机制", "最佳实践与落地规范", "常见问题与排查思路"}
	}
}

func isASCIIAlphaNumByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
}

// asciiLower lowercases only ASCII letters so byte offsets found in the result index the input.
func asciiLower(s string) string {
	for i := range len(s) {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

func isMostlyASCII(s string) bool {
	asciiCount, nonASCIICount := 0, 0
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' {
			continue
		}
		if r < 128 {
			asciiCount++
		} else {
			nonASCIICount++
		}
	}
	return asciiCount > 0 && nonASCIICount == 0
}

func buildFallback3TierTopology(prompt, diagramKind string) *SemanticTopologyV1 {
	title := SanitizePlainText(prompt, 48)
	if title == "" {
		title = "标准三层云原生系统架构"
	}
	kind := diagramKind
	if !validDiagKinds[kind] {
		kind = "architecture"
	}
	return &SemanticTopologyV1{
		SchemaVersion: "1.0", DiagramKind: kind, Title: title,
		Direction: "LR", RenderStyle: "formal",
		Groups: []TopologyGroup{
			{ID: "g_entry", Label: "接入层", Kind: "zone", Tone: "blue"},
			{ID: "g_app", Label: "业务服务层", Kind: "cluster", Tone: "slate"},
			{ID: "g_data", Label: "数据持久化层", Kind: "zone", Tone: "green"},
		},
		Nodes: []TopologyNode{
			{ID: "n_web", Label: "客户端入口", SubLabel: "Web / Mobile", Shape: "rounded", IconSemantic: "client.browser", GroupID: "g_entry", LayerHint: 0, RoleTag: "public_entry", ReplicaHint: "ha"},
			{ID: "n_gw", Label: "API 网关", SubLabel: "鉴权 / 限流 / TLS", Shape: "hexagon", IconSemantic: "gateway.api", GroupID: "g_entry", LayerHint: 1, RoleTag: "gateway", ReplicaHint: "ha"},
			{ID: "n_svc", Label: "核心业务服务", SubLabel: "高可用无状态集群", Shape: "rounded", IconSemantic: "compute.service", GroupID: "g_app", LayerHint: 2, RoleTag: "service", ReplicaHint: "cluster"},
			{ID: "n_cache", Label: "Redis 缓存", SubLabel: "热点加速", Shape: "cylinder", IconSemantic: "cache.redis", GroupID: "g_data", LayerHint: 3, RoleTag: "cache", ReplicaHint: "ha"},
			{ID: "n_db", Label: "关系型主从库", SubLabel: "数据持久化", Shape: "cylinder", IconSemantic: "db.postgres", GroupID: "g_data", LayerHint: 3, RoleTag: "database", ReplicaHint: "ha"},
		},
		Edges: []TopologyEdge{
			{ID: "e1", Source: "n_web", Target: "n_gw", Label: "HTTPS", Kind: "sync"},
			{ID: "e2", Source: "n_gw", Target: "n_svc", Label: "RPC", Kind: "sync"},
			{ID: "e3", Source: "n_svc", Target: "n_cache", Label: "缓存读取", Kind: "data"},
			{ID: "e4", Source: "n_svc", Target: "n_db", Label: "事务落库", Kind: "data"},
		},
	}
}

// ============================================================================
// Skill 2: auto_beautify (Grid snap alignment + Sugiyama + Orthogonal Obstacle-Avoiding Reroute)
// ============================================================================

// BeautifyOptions configures auto_beautify behavior.
type BeautifyOptions struct {
	Direction            string
	SelectedIDs          []string
	PreserveManualRoutes bool
}

// AutoBeautify aligns and cleanly re-layouts an existing SceneDocument via internal/layout,
// returning atomic collab Mutations and PreviewElements.
func (e *OfflineSkillEngine) AutoBeautify(ctx context.Context, doc *graph.SceneDocument, opts BeautifyOptions) (*CompiledResult, error) {
	if doc == nil || len(doc.Elements) == 0 {
		return &CompiledResult{}, nil
	}
	dir := layout.Direction(strings.ToUpper(strings.TrimSpace(opts.Direction)))
	if dir == "" {
		dir = layout.DirLR
	}

	selectedSet := make(map[string]bool, len(opts.SelectedIDs))
	for _, id := range opts.SelectedIDs {
		selectedSet[id] = true
	}

	gInput := layout.FromSceneDocument(doc)
	if len(selectedSet) > 0 {
		// Lock all non-selected nodes/containers so only selected subgraph is beautified
		for i := range gInput.Nodes {
			if !selectedSet[gInput.Nodes[i].ID] {
				gInput.Nodes[i].Locked = true
			}
		}
		for i := range gInput.Containers {
			if !selectedSet[gInput.Containers[i].ID] {
				gInput.Containers[i].Locked = true
			}
		}
	}

	// Normalize degenerate node dimensions & apply initial ±16px alignment snap hints
	for i := range gInput.Nodes {
		if gInput.Nodes[i].Width < 40 {
			gInput.Nodes[i].Width = 160
		}
		if gInput.Nodes[i].Height < 24 {
			gInput.Nodes[i].Height = 68
		}
		gInput.Nodes[i].X = math.Round(gInput.Nodes[i].X/16.0) * 16.0
		gInput.Nodes[i].Y = math.Round(gInput.Nodes[i].Y/16.0) * 16.0
	}

	routeEdges := true
	autoRes, err := e.layoutEngine.AutoLayout(ctx, layout.AutoLayoutRequest{
		Graph:     gInput,
		Direction: dir,
		Options: layout.AutoLayoutOptions{
			NodeSep:              48,
			RankSep:              84,
			ContainerPadding:     32,
			RouteEdges:           &routeEdges,
			PreserveManualRoutes: opts.PreserveManualRoutes,
		},
	})
	if err != nil {
		return nil, err
	}

	var mutations []collab.Mutation
	var previews []PreviewElement
	for _, np := range autoRes.Patch.Nodes {
		el := doc.Elements[np.ID]
		if el == nil {
			continue
		}
		nx, ny := platform.Q2(np.X), platform.Q2(np.Y)
		mutations = append(mutations, collab.Mutation{
			Kind:        "set_fields",
			ElementID:   np.ID,
			ElementType: el.Type,
			Fields:      map[string]any{"x": nx, "y": ny},
		})
		pe := elementToPreview(el, "update")
		pe.X, pe.Y = nx, ny
		previews = append(previews, pe)
	}
	for _, cp := range autoRes.Patch.Containers {
		el := doc.Elements[cp.ID]
		if el == nil {
			continue
		}
		cx, cy, cw, ch := platform.Q2(cp.X), platform.Q2(cp.Y), platform.Q2(cp.Width), platform.Q2(cp.Height)
		mutations = append(mutations, collab.Mutation{
			Kind:        "set_fields",
			ElementID:   cp.ID,
			ElementType: el.Type,
			Fields:      map[string]any{"x": cx, "y": cy, "width": cw, "height": ch},
		})
		pe := elementToPreview(el, "update")
		pe.X, pe.Y, pe.Width, pe.Height = cx, cy, cw, ch
		previews = append(previews, pe)
	}
	for _, er := range autoRes.Patch.Edges {
		el := doc.Elements[er.EdgeID]
		if el == nil {
			continue
		}
		mutations = append(mutations, collab.Mutation{
			Kind:        "set_fields",
			ElementID:   er.EdgeID,
			ElementType: "edge",
			Fields: map[string]any{
				"props.sourcePoint": er.SourcePoint,
				"props.targetPoint": er.TargetPoint,
				"props.waypoints":   er.Waypoints,
				"props.sourcePort":  er.SourcePort,
				"props.targetPort":  er.TargetPort,
				"props.routeMode":   er.RouteMode,
			},
		})
		pe := elementToPreview(el, "update")
		sp, tp := er.SourcePoint, er.TargetPoint
		pe.SourcePoint, pe.TargetPoint = &sp, &tp
		full := make([]graph.Point, 0, len(er.Waypoints)+2)
		full = append(full, sp)
		full = append(full, er.Waypoints...)
		full = append(full, tp)
		pe.Waypoints = full
		previews = append(previews, pe)
	}

	var warnings []string
	for _, w := range autoRes.Warnings {
		warnings = append(warnings, w.Code+": "+w.Reason)
	}

	return &CompiledResult{
		Mutations:       mutations,
		PreviewElements: previews,
		Warnings:        warnings,
		UpdatedCount:    len(mutations),
	}, nil
}

// ============================================================================
// Skill 3: architecture_audit (8 Real Engineering Rules + Tarjan SCC + QuickFixPatch)
// ============================================================================

type auditNodeInfo struct {
	id          string
	el          *graph.Element
	label       string
	lowerLabel  string
	roleTag     string
	icon        string
	replicaHint string
	shape       string
}

type auditEdgeInfo struct {
	id            string
	source        string
	target        string
	label         string
	bidirectional bool
}

// AuditArchitecture runs 8 deterministic engineering rules (including Tarjan SCC cycle detection)
// on a SceneDocument, outputting exact affected element IDs and one-click applicable quickFixPatch.
func (e *OfflineSkillEngine) AuditArchitecture(doc *graph.SceneDocument, includeQuickFix bool) *AuditReportV1 {
	report := &AuditReportV1{
		Engine:   "offline_rules",
		Score:    100,
		Findings: []AuditFinding{},
	}
	if doc == nil {
		report.Summary = "空文档，无需体检"
		return report
	}
	report.DocID = doc.DocID
	report.DocSeq = doc.Seq

	// Extract normalized node & edge graph
	nodes := make(map[string]*auditNodeInfo)
	var nodeIDs []string
	var edges []auditEdgeInfo

	for id, el := range doc.Elements {
		if el == nil || el.IsDeleted {
			continue
		}
		if el.Type == "edge" {
			src, _ := el.Props["sourceId"].(string)
			dst, _ := el.Props["targetId"].(string)
			if src == "" || dst == "" {
				continue
			}
			bidir, _ := el.Props["bidirectional"].(bool)
			lbl := extractEdgeLabelText(el)
			edges = append(edges, auditEdgeInfo{id: id, source: src, target: dst, label: lbl, bidirectional: bidir})
			continue
		}
		if graph.IsContainerType(el.Type) {
			continue
		}
		lbl := ""
		if el.Label != nil {
			lbl = el.Label.Text
		}
		roleTag := inferRoleTag(el, lbl)
		icon, _ := el.Props["iconSemantic"].(string)
		rep, _ := el.Props["replicaHint"].(string)
		if rep == "" {
			rep, _ = el.Metadata["replicaHint"].(string)
		}
		if rep == "" {
			rep = inferReplicaHint(lbl)
		}
		shape, _ := el.Props["shapeKind"].(string)
		if shape == "" {
			shape, _ = el.Props["shape"].(string)
		}
		nodes[id] = &auditNodeInfo{
			id:          id,
			el:          el,
			label:       lbl,
			lowerLabel:  strings.ToLower(lbl),
			roleTag:     roleTag,
			icon:        strings.ToLower(icon),
			replicaHint: rep,
			shape:       shape,
		}
		nodeIDs = append(nodeIDs, id)
	}
	sort.Strings(nodeIDs)
	sort.Slice(edges, func(i, j int) bool { return edges[i].id < edges[j].id })

	outAdj := make(map[string][]auditEdgeInfo)
	inAdj := make(map[string][]auditEdgeInfo)
	for _, ed := range edges {
		if _, ok1 := nodes[ed.source]; ok1 {
			if _, ok2 := nodes[ed.target]; ok2 {
				outAdj[ed.source] = append(outAdj[ed.source], ed)
				inAdj[ed.target] = append(inAdj[ed.target], ed)
			}
		}
	}

	isNonArchOnly := len(nodes) > 0
	for _, id := range nodeIDs {
		t := nodes[id].el.Type
		if t != "er_table" && t != "wireframe" && t != "sticky" {
			isNonArchOnly = false
			break
		}
	}

	addFinding := func(f AuditFinding) {
		if !includeQuickFix {
			f.QuickFixPatch = nil
		}
		report.Findings = append(report.Findings, f)
		switch f.Severity {
		case "critical":
			report.Score -= 18
		case "high":
			report.Score -= 10
		case "medium":
			report.Score -= 5
		case "info":
			report.Score -= 1
		}
	}

	// ---- Rule 1: ARCH_PUBLIC_DB (critical) — public_entry directly connects to database ----
	for _, ed := range edges {
		src := nodes[ed.source]
		dst := nodes[ed.target]
		if src != nil && dst != nil && src.roleTag == "public_entry" && dst.roleTag == "database" {
			var qf *SemanticPatchV1
			if includeQuickFix {
				qf = &SemanticPatchV1{
					SchemaVersion:      "1.0",
					BaseDocSeq:         doc.Seq,
					Summary:            "修复公网直连数据库：插入 API 网关与业务服务层",
					LockExistingCoords: true,
					AnchorElementIDs:   []string{src.id, dst.id},
					RemoveIDs:          []string{ed.id},
					AddNodes: []TopologyNode{
						{
							ID: "tmp_fix_gw", Label: "API Gateway", SubLabel: "WAF / JWT 鉴权 / 限流",
							Shape: "hexagon", IconSemantic: "gateway.api", RoleTag: "gateway", ReplicaHint: "ha",
							RelativeTo: &RelativePlacement{TargetID: src.id, Placement: "right"},
						},
						{
							ID: "tmp_fix_svc", Label: "核心业务服务", SubLabel: "参数校验 / 最小权限访问",
							Shape: "rounded", IconSemantic: "compute.service", RoleTag: "service", ReplicaHint: "cluster",
							RelativeTo: &RelativePlacement{TargetID: "tmp_fix_gw", Placement: "right"},
						},
					},
					AddEdges: []TopologyEdge{
						{ID: "tmp_fix_e1", Source: src.id, Target: "tmp_fix_gw", Label: "HTTPS", Kind: "sync"},
						{ID: "tmp_fix_e2", Source: "tmp_fix_gw", Target: "tmp_fix_svc", Label: "gRPC", Kind: "sync"},
						{ID: "tmp_fix_e3", Source: "tmp_fix_svc", Target: dst.id, Label: "内网事务访问", Kind: "data"},
					},
				}
			}
			addFinding(AuditFinding{
				RuleID:        "ARCH_PUBLIC_DB",
				Severity:      "critical",
				Title:         "公网入口直连数据库高危风险",
				Description:   fmt.Sprintf("公网入口「%s」与数据库「%s」存在直接连线，缺少网关鉴权与业务服务隔离层。", firstLine(src.label), firstLine(dst.label)),
				AffectedIDs:   []string{src.id, dst.id, ed.id},
				Suggestion:    "在公网入口与数据库之间插入 API Gateway 与核心业务服务层，并将数据库置于内网私有子网。",
				QuickFixPatch: qf,
			})
		}
	}

	// ---- Rule 2: ARCH_SPOF (high) — Single Point of Failure on critical path ----
	for _, id := range nodeIDs {
		n := nodes[id]
		if n.roleTag != "gateway" && n.roleTag != "service" && n.roleTag != "database" && n.roleTag != "queue" {
			continue
		}
		inDeg := len(inAdj[id])
		outDeg := len(outAdj[id])
		if inDeg < 2 && outDeg < 2 && !(n.roleTag == "database" && inDeg >= 1) && !(n.roleTag == "gateway" && outDeg >= 1) {
			continue
		}
		if n.replicaHint == "ha" || n.replicaHint == "cluster" || hasHAKeyword(n.lowerLabel) {
			continue
		}
		ha := "ha"
		sub := "高可用主从 / 多副本集群 (HA)"
		qf := &SemanticPatchV1{
			SchemaVersion:      "1.0",
			BaseDocSeq:         doc.Seq,
			Summary:            fmt.Sprintf("为「%s」启用高可用（HA）多副本冗余", firstLine(n.label)),
			LockExistingCoords: true,
			AnchorElementIDs:   []string{n.id},
			UpdateNodes: []NodePatch{
				{ID: n.id, ReplicaHint: &ha, SubLabel: &sub},
			},
		}
		addFinding(AuditFinding{
			RuleID:        "ARCH_SPOF",
			Severity:      "high",
			Title:         fmt.Sprintf("关键节点「%s」存在单点故障（SPOF）", firstLine(n.label)),
			Description:   fmt.Sprintf("节点「%s」（角色：%s，入度=%d/出度=%d）当前为单实例部署，节点宕机将导致全链路中断。", firstLine(n.label), n.roleTag, inDeg, outDeg),
			AffectedIDs:   []string{n.id},
			Suggestion:    "升级为多可用区主从/集群部署（replicaHint=ha/cluster）并配置自动故障转移。",
			QuickFixPatch: qf,
		})
	}

	// ---- Rule 3: ARCH_MISSING_CACHE (medium) — service/gateway writes/reads DB with no cache ----
	if !isNonArchOnly {
		for _, id := range nodeIDs {
			n := nodes[id]
			if n.roleTag != "service" && n.roleTag != "gateway" {
				continue
			}
			var dbTargets []string
			hasCache := false
			for _, ed := range outAdj[id] {
				if dst := nodes[ed.target]; dst != nil {
					if dst.roleTag == "database" {
						dbTargets = append(dbTargets, dst.id)
					}
					if dst.roleTag == "cache" {
						hasCache = true
					}
				}
			}
			if len(dbTargets) > 0 && !hasCache {
				qf := &SemanticPatchV1{
					SchemaVersion:      "1.0",
					BaseDocSeq:         doc.Seq,
					Summary:            fmt.Sprintf("为「%s」增加 Redis 热点缓存层", firstLine(n.label)),
					LockExistingCoords: true,
					AnchorElementIDs:   []string{n.id},
					AddNodes: []TopologyNode{
						{
							ID: "tmp_fix_cache_" + shortSuffix(n.id), Label: "Redis 缓存", SubLabel: "Cache Aside / 热点抗压",
							Shape: "cylinder", IconSemantic: "cache.redis", RoleTag: "cache", ReplicaHint: "ha",
							RelativeTo: &RelativePlacement{TargetID: n.id, Placement: "below"},
						},
					},
					AddEdges: []TopologyEdge{
						{ID: "tmp_fix_ec_" + shortSuffix(n.id), Source: n.id, Target: "tmp_fix_cache_" + shortSuffix(n.id), Label: "热点读取", Kind: "data"},
					},
				}
				addFinding(AuditFinding{
					RuleID:        "ARCH_MISSING_CACHE",
					Severity:      "medium",
					Title:         fmt.Sprintf("核心服务「%s」直击数据库缺少缓存层", firstLine(n.label)),
					Description:   fmt.Sprintf("「%s」直接访问数据库且未连接任何缓存节点，高并发场景下易引发数据库连接池打满。", firstLine(n.label)),
					AffectedIDs:   append([]string{n.id}, dbTargets...),
					Suggestion:    "在服务与数据库之间引入 Redis Cluster 实现 Cache Aside 读缓存与热点保护。",
					QuickFixPatch: qf,
				})
			}
		}
	}

	// ---- Rule 4: ARCH_CYCLE_DEP (high) — Tarjan SCC strongly connected components >= 2 ----
	sccs := tarjanSCC(nodeIDs, outAdj)
	for idx, comp := range sccs {
		if len(comp) < 2 {
			continue
		}
		sort.Strings(comp)
		// Find a back-edge inside SCC to propose decoupling via async MQ
		compSet := make(map[string]bool, len(comp))
		for _, cid := range comp {
			compSet[cid] = true
		}
		var breakEdge *auditEdgeInfo
		for _, cid := range comp {
			for i := range outAdj[cid] {
				ed := outAdj[cid][i]
				if !ed.bidirectional && compSet[ed.target] {
					breakEdge = &ed
				}
			}
		}
		var qf *SemanticPatchV1
		if breakEdge != nil {
			mqID := fmt.Sprintf("tmp_fix_mq_%d", idx+1)
			qf = &SemanticPatchV1{
				SchemaVersion:      "1.0",
				BaseDocSeq:         doc.Seq,
				Summary:            "引入异步 Kafka 事件队列打破循环依赖",
				LockExistingCoords: true,
				AnchorElementIDs:   comp,
				RemoveIDs:          []string{breakEdge.id},
				AddNodes: []TopologyNode{
					{
						ID: mqID, Label: "Kafka 事件总线", SubLabel: "异步解耦打破环路",
						Shape: "rounded", IconSemantic: "mq.kafka", RoleTag: "queue", ReplicaHint: "cluster",
						RelativeTo: &RelativePlacement{TargetID: breakEdge.source, Placement: "below"},
					},
				},
				AddEdges: []TopologyEdge{
					{ID: fmt.Sprintf("tmp_fix_mqe1_%d", idx+1), Source: breakEdge.source, Target: mqID, Label: "Publish Event", Kind: "async", Style: "dashed"},
					{ID: fmt.Sprintf("tmp_fix_mqe2_%d", idx+1), Source: mqID, Target: breakEdge.target, Label: "Consume", Kind: "async", Style: "dashed"},
				},
			}
		}
		var names []string
		for _, cid := range comp {
			names = append(names, firstLine(nodes[cid].label))
		}
		addFinding(AuditFinding{
			RuleID:        "ARCH_CYCLE_DEP",
			Severity:      "high",
			Title:         fmt.Sprintf("检测到 %d 节点服务循环依赖环路", len(comp)),
			Description:   fmt.Sprintf("Tarjan 强连通分量检测到有向环路：%s，易引发级联雪崩与部署死锁。", strings.Join(names, " → ")),
			AffectedIDs:   comp,
			Suggestion:    "使用异步事件消息队列（Kafka/RabbitMQ）替代反向同步调用，或抽离公共领域服务。",
			QuickFixPatch: qf,
		})
	}

	// ---- Rule 5: ARCH_MISSING_LB (high) — public_entry fans out directly to >= 2 services/gateways without LB ----
	if !isNonArchOnly {
		hasLB := false
		for _, id := range nodeIDs {
			n := nodes[id]
			if n.icon == "gateway.lb" || strings.Contains(n.lowerLabel, "load balanc") ||
				strings.Contains(n.lowerLabel, "负载均衡") || strings.Contains(n.lowerLabel, "nginx") ||
				strings.Contains(n.lowerLabel, "slb") || strings.Contains(n.lowerLabel, "alb") ||
				strings.Contains(n.lowerLabel, "ingress") || strings.Contains(n.lowerLabel, " lb") {
				hasLB = true
				break
			}
		}
		if !hasLB {
			for _, id := range nodeIDs {
				n := nodes[id]
				if n.roleTag != "public_entry" {
					continue
				}
				var fanoutTargets []string
				var fanoutEdges []string
				for _, ed := range outAdj[id] {
					if dst := nodes[ed.target]; dst != nil && (dst.roleTag == "service" || dst.roleTag == "gateway") {
						fanoutTargets = append(fanoutTargets, dst.id)
						fanoutEdges = append(fanoutEdges, ed.id)
					}
				}
				if len(fanoutTargets) >= 2 {
					lbID := "tmp_fix_lb_" + shortSuffix(n.id)
					addEdges := []TopologyEdge{
						{ID: "tmp_fix_lbe0_" + shortSuffix(n.id), Source: n.id, Target: lbID, Label: "HTTPS", Kind: "sync"},
					}
					for idx, tid := range fanoutTargets {
						addEdges = append(addEdges, TopologyEdge{
							ID: fmt.Sprintf("tmp_fix_lbe%d_%s", idx+1, shortSuffix(n.id)), Source: lbID, Target: tid, Label: "L7 负载均衡", Kind: "sync",
						})
					}
					qf := &SemanticPatchV1{
						SchemaVersion:      "1.0",
						BaseDocSeq:         doc.Seq,
						Summary:            "在入口与多后端服务间插入高可用负载均衡器（LB）",
						LockExistingCoords: true,
						AnchorElementIDs:   append([]string{n.id}, fanoutTargets...),
						RemoveIDs:          fanoutEdges,
						AddNodes: []TopologyNode{
							{
								ID: lbID, Label: "负载均衡 LB", SubLabel: "L7 健康检查 / 流量分发",
								Shape: "hexagon", IconSemantic: "gateway.lb", RoleTag: "gateway", ReplicaHint: "ha",
								RelativeTo: &RelativePlacement{TargetID: n.id, Placement: "right"},
							},
						},
						AddEdges: addEdges,
					}
					addFinding(AuditFinding{
						RuleID:        "ARCH_MISSING_LB",
						Severity:      "high",
						Title:         "入口直连多服务实例缺少负载均衡层",
						Description:   fmt.Sprintf("入口「%s」直接扇出至 %d 个下游节点，缺少统一负载均衡与故障摘除能力。", firstLine(n.label), len(fanoutTargets)),
						AffectedIDs:   append([]string{n.id}, fanoutTargets...),
						Suggestion:    "在公网入口后方前置高可用 L7 负载均衡器（Nginx/Envoy/SLB）统一分发流量。",
						QuickFixPatch: qf,
					})
				}
			}
		}
	}

	// ---- Rule 6: ARCH_MISSING_OBSERVABILITY (medium) — >=3 backend nodes with zero monitoring ----
	if !isNonArchOnly {
		var backendIDs []string
		hasMonitoring := false
		for _, id := range nodeIDs {
			n := nodes[id]
			if n.roleTag == "monitoring" || strings.HasPrefix(n.icon, "obs.") ||
				strings.Contains(n.lowerLabel, "prometheus") || strings.Contains(n.lowerLabel, "grafana") ||
				strings.Contains(n.lowerLabel, "监控") || strings.Contains(n.lowerLabel, "可观测") ||
				strings.Contains(n.lowerLabel, "otel") || strings.Contains(n.lowerLabel, "jaeger") {
				hasMonitoring = true
				break
			}
			if n.roleTag == "gateway" || n.roleTag == "service" || n.roleTag == "worker" || n.roleTag == "database" || n.roleTag == "queue" {
				backendIDs = append(backendIDs, id)
			}
		}
		if !hasMonitoring && len(backendIDs) >= 3 {
			anchorID := backendIDs[0]
			qf := &SemanticPatchV1{
				SchemaVersion:      "1.0",
				BaseDocSeq:         doc.Seq,
				Summary:            "补充统一可观测性平台（Metrics / Logs / Trace）",
				LockExistingCoords: true,
				AnchorElementIDs:   []string{anchorID},
				AddNodes: []TopologyNode{
					{
						ID: "tmp_fix_obs", Label: "可观测性平台", SubLabel: "Prometheus + OTel + Grafana",
						Shape: "rounded", IconSemantic: "obs.dashboard", RoleTag: "monitoring", ReplicaHint: "ha",
						RelativeTo: &RelativePlacement{TargetID: anchorID, Placement: "below"},
					},
				},
				AddEdges: []TopologyEdge{
					{ID: "tmp_fix_eobs", Source: anchorID, Target: "tmp_fix_obs", Label: "OTel Telemetry", Kind: "async", Style: "dashed"},
				},
			}
			addFinding(AuditFinding{
				RuleID:        "ARCH_MISSING_OBSERVABILITY",
				Severity:      "medium",
				Title:         "架构缺少统一可观测性与监控告警体系",
				Description:   fmt.Sprintf("当前架构包含 %d 个核心后端组件，但未配置指标监控、链路追踪或日志告警节点。", len(backendIDs)),
				AffectedIDs:   backendIDs,
				Suggestion:    "引入 OpenTelemetry + Prometheus + Grafana 可观测性体系并配置核心 SLO 告警。",
				QuickFixPatch: qf,
			})
		}
	}

	// ---- Rule 7: ARCH_UNSECURED_GATEWAY (high) — gateway lacks auth/WAF/rate-limit/TLS protection ----
	if !isNonArchOnly {
		hasAuthNode := false
		for _, id := range nodeIDs {
			n := nodes[id]
			if strings.HasPrefix(n.icon, "security.") || strings.Contains(n.lowerLabel, "waf") ||
				strings.Contains(n.lowerLabel, "auth") || strings.Contains(n.lowerLabel, "iam") ||
				strings.Contains(n.lowerLabel, "鉴权") || strings.Contains(n.lowerLabel, "认证") {
				hasAuthNode = true
				break
			}
		}
		for _, id := range nodeIDs {
			n := nodes[id]
			if n.roleTag != "gateway" {
				continue
			}
			if hasSecurityKeyword(n.lowerLabel) || hasAuthNode {
				continue
			}
			secSub := "WAF / JWT 鉴权 / 限流熔断 / TLS 1.3"
			qf := &SemanticPatchV1{
				SchemaVersion:      "1.0",
				BaseDocSeq:         doc.Seq,
				Summary:            fmt.Sprintf("为网关「%s」加固鉴权、WAF 与限流策略", firstLine(n.label)),
				LockExistingCoords: true,
				AnchorElementIDs:   []string{n.id},
				UpdateNodes: []NodePatch{
					{ID: n.id, SubLabel: &secSub},
				},
				AddNodes: []TopologyNode{
					{
						ID: "tmp_fix_auth_" + shortSuffix(n.id), Label: "统一认证中心 IAM", SubLabel: "OAuth2 / JWT / RBAC",
						Shape: "rounded", IconSemantic: "security.auth", RoleTag: "service", ReplicaHint: "ha",
						RelativeTo: &RelativePlacement{TargetID: n.id, Placement: "above"},
					},
				},
				AddEdges: []TopologyEdge{
					{ID: "tmp_fix_eauth_" + shortSuffix(n.id), Source: n.id, Target: "tmp_fix_auth_" + shortSuffix(n.id), Label: "令牌校验", Kind: "sync"},
				},
			}
			addFinding(AuditFinding{
				RuleID:        "ARCH_UNSECURED_GATEWAY",
				Severity:      "high",
				Title:         fmt.Sprintf("网关「%s」未声明鉴权与防护机制", firstLine(n.label)),
				Description:   fmt.Sprintf("接入网关「%s」未标注 JWT/OAuth2 鉴权、WAF 或限流策略，且未连接统一认证中心。", firstLine(n.label)),
				AffectedIDs:   []string{n.id},
				Suggestion:    "在网关层强制启用 TLS 1.3、WAF、令牌鉴权与租户级限流，并对接统一 IAM 认证中心。",
				QuickFixPatch: qf,
			})
		}
	}

	// ---- Rule 8: ARCH_ORPHAN_NODE (info) — isolated node with 0 in-edges and 0 out-edges ----
	if len(nodeIDs) >= 2 {
		for _, id := range nodeIDs {
			n := nodes[id]
			if n.el.Type == "sticky" || n.el.Type == "text" || n.el.Type == "wireframe" || n.shape == "note" {
				continue
			}
			if len(inAdj[id]) == 0 && len(outAdj[id]) == 0 {
				qf := &SemanticPatchV1{
					SchemaVersion:      "1.0",
					BaseDocSeq:         doc.Seq,
					Summary:            fmt.Sprintf("清理孤岛节点「%s」", firstLine(n.label)),
					LockExistingCoords: true,
					AnchorElementIDs:   []string{n.id},
					RemoveIDs:          []string{n.id},
				}
				addFinding(AuditFinding{
					RuleID:        "ARCH_ORPHAN_NODE",
					Severity:      "info",
					Title:         fmt.Sprintf("发现未连线孤岛节点「%s」", firstLine(n.label)),
					Description:   fmt.Sprintf("节点「%s」入度与出度均为 0，未参与任何拓扑链路。", firstLine(n.label)),
					AffectedIDs:   []string{n.id},
					Suggestion:    "将其接入主链路或一键清理冗余占位节点。",
					QuickFixPatch: qf,
				})
			}
		}
	}

	if report.Score < 0 {
		report.Score = 0
	}
	if len(report.Findings) == 0 {
		report.Summary = "架构体检通过（100 分），未发现明显高可用或安全缺陷。"
	} else {
		report.Summary = fmt.Sprintf("架构健康分 %d/100，共检出 %d 项工程改进建议（均已附一键修复补丁）。", report.Score, len(report.Findings))
	}
	return report
}

// tarjanSCC runs linear-time O(V + E) Tarjan's strongly connected components algorithm.
// Ignores edges explicitly marked bidirectional=true (intended two-way channels).
func tarjanSCC(nodeIDs []string, outAdj map[string][]auditEdgeInfo) [][]string {
	index := 0
	indices := make(map[string]int, len(nodeIDs))
	lowlink := make(map[string]int, len(nodeIDs))
	onStack := make(map[string]bool, len(nodeIDs))
	var stack []string
	var result [][]string

	var strongConnect func(v string)
	strongConnect = func(v string) {
		index++
		indices[v] = index
		lowlink[v] = index
		stack = append(stack, v)
		onStack[v] = true

		for _, ed := range outAdj[v] {
			if ed.bidirectional || ed.target == v {
				continue
			}
			w := ed.target
			if indices[w] == 0 {
				strongConnect(w)
				if lowlink[w] < lowlink[v] {
					lowlink[v] = lowlink[w]
				}
			} else if onStack[w] {
				if indices[w] < lowlink[v] {
					lowlink[v] = indices[w]
				}
			}
		}

		if lowlink[v] == indices[v] {
			var comp []string
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp = append(comp, w)
				if w == v {
					break
				}
			}
			result = append(result, comp)
		}
	}

	for _, id := range nodeIDs {
		if indices[id] == 0 {
			strongConnect(id)
		}
	}
	return result
}

func extractEdgeLabelText(el *graph.Element) string {
	if el == nil {
		return ""
	}
	if el.Props != nil {
		if m, ok := el.Props["edgeLabel"].(map[string]any); ok {
			if txt, ok := m["text"].(string); ok && strings.TrimSpace(txt) != "" {
				return txt
			}
		}
	}
	if el.Label != nil {
		return el.Label.Text
	}
	return ""
}

func containsASCIIWord(lower, word string) bool {
	if word == "" || len(lower) < len(word) {
		return false
	}
	isWordChar := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
	}
	start := 0
	for {
		idx := strings.Index(lower[start:], word)
		if idx < 0 {
			return false
		}
		abs := start + idx
		leftOK := abs == 0 || !isWordChar(lower[abs-1])
		rightPos := abs + len(word)
		rightOK := rightPos >= len(lower) || !isWordChar(lower[rightPos])
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
	}
}

func inferRoleTag(el *graph.Element, label string) string {
	if r, ok := el.Props["roleTag"].(string); ok && r != "" {
		return r
	}
	if r, ok := el.Metadata["roleTag"].(string); ok && r != "" {
		return r
	}
	l := strings.ToLower(label)
	ic, _ := el.Props["iconSemantic"].(string)
	ic = strings.ToLower(ic)
	iconRef, _ := el.Props["iconRef"].(string)
	iconRef = strings.ToLower(iconRef)
	switch {
	case strings.HasPrefix(ic, "client.") ||
		iconRef == "builtin:web-spa" || iconRef == "builtin:mobile-client" ||
		iconRef == "builtin:end-user" || iconRef == "builtin:iot-device" ||
		iconRef == "builtin:cli-terminal" || iconRef == "builtin:cdn-cache" ||
		strings.Contains(l, "browser") || strings.Contains(l, "web app") ||
		strings.Contains(l, "mobile app") || containsASCIIWord(l, "web") ||
		containsASCIIWord(l, "app") || containsASCIIWord(l, "ios") ||
		containsASCIIWord(l, "android") || containsASCIIWord(l, "client") ||
		containsASCIIWord(l, "cdn") || strings.Contains(l, "小程序") ||
		strings.Contains(l, "客户端") || strings.Contains(l, "公网") ||
		(strings.Contains(l, "用户") && !strings.Contains(l, "服务") && !strings.Contains(l, "数据库") && !strings.Contains(l, "表") && !strings.Contains(l, "中心")):
		return "public_entry"
	case strings.HasPrefix(ic, "gateway.") ||
		iconRef == "builtin:api-gateway" || iconRef == "builtin:load-balancer" ||
		iconRef == "builtin:ingress-ctrl" || iconRef == "k8s:ing" ||
		containsASCIIWord(l, "gateway") || strings.Contains(l, "网关") ||
		strings.Contains(l, "nginx") || containsASCIIWord(l, "ingress") ||
		strings.Contains(l, "负载均衡"):
		return "gateway"
	case strings.HasPrefix(ic, "cache.") || iconRef == "builtin:kv-cache" ||
		strings.Contains(l, "redis") || strings.Contains(l, "memcached") || strings.Contains(l, "缓存"):
		return "cache"
	case strings.HasPrefix(ic, "mq.") || iconRef == "builtin:event-stream" ||
		iconRef == "builtin:message-queue" || iconRef == "builtin:event-bus" ||
		strings.Contains(l, "kafka") || strings.Contains(l, "rabbit") ||
		strings.Contains(l, "rocketmq") || strings.Contains(l, "队列") || strings.Contains(l, "消息总线"):
		return "queue"
	case strings.HasPrefix(ic, "db.") || el.Type == "er_table" ||
		iconRef == "builtin:relational-db" || iconRef == "builtin:document-nosql" ||
		iconRef == "builtin:vector-db" || iconRef == "builtin:timeseries-db" ||
		iconRef == "builtin:graph-db" || iconRef == "builtin:data-warehouse" ||
		strings.Contains(l, "postgres") || strings.Contains(l, "mysql") ||
		strings.Contains(l, "数据库") || containsASCIIWord(l, "db") ||
		strings.Contains(l, "主库") || strings.Contains(l, "mongo") ||
		strings.Contains(l, "达梦") || strings.Contains(l, "金仓"):
		return "database"
	case strings.HasPrefix(ic, "obs.") || iconRef == "builtin:metrics-store" ||
		iconRef == "builtin:ops-dashboard" || iconRef == "builtin:distributed-trace" ||
		iconRef == "builtin:log-explorer" || iconRef == "builtin:alert-manager" ||
		strings.Contains(l, "prometheus") || strings.Contains(l, "grafana") ||
		strings.Contains(l, "监控") || strings.Contains(l, "可观测"):
		return "monitoring"
	case strings.Contains(l, "service") || strings.Contains(l, "服务") || strings.Contains(l, "引擎") || containsASCIIWord(l, "api"):
		return "service"
	default:
		return ""
	}
}

func inferReplicaHint(label string) string {
	if hasHAKeyword(strings.ToLower(label)) {
		return "ha"
	}
	return "single"
}

func hasHAKeyword(lower string) bool {
	for _, kw := range []string{"集群", "主从", "主备", "多活", "高可用", "哨兵", "cluster", " ha", "(ha)", "replica", "multi-az"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func hasSecurityKeyword(lower string) bool {
	for _, kw := range []string{"jwt", "oauth", "auth", "waf", "tls", "ssl", "鉴权", "认证", "限流", "防火墙", "安全", "rbac"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return strings.TrimSpace(s)
}

func shortSuffix(id string) string {
	if len(id) <= 6 {
		return id
	}
	return id[len(id)-6:]
}

// ============================================================================
// Skill 4: ddl_or_mermaid_enhance (SQL DDL / Mermaid semantic clustering + icon matching)
// ============================================================================

// EnhanceRequest configures ddl_or_mermaid_enhance.
type EnhanceRequest struct {
	Source  string `json:"source"`
	Format  string `json:"format,omitempty"`  // auto | sql_ddl | mermaid
	Dialect string `json:"dialect,omitempty"` // auto | mysql | postgres | sqlite | dm8 | kingbase
	Title   string `json:"title,omitempty"`
}

// EnhanceResult returns the enhanced semantic topology and compiled zero-overlap scene.
type EnhanceResult struct {
	DetectedFormat  string              `json:"detectedFormat"`
	DetectedDialect string              `json:"detectedDialect"`
	Topology        *SemanticTopologyV1 `json:"topology"`
	Compiled        *CompiledResult     `json:"compiled"`
	TableCount      int                 `json:"tableCount"`
	RelationCount   int                 `json:"relationCount"`
	GroupCount      int                 `json:"groupCount"`
}

// EnhanceDDLOrMermaid parses SQL DDL or Mermaid via internal/codec, automatically clusters nodes into
// semantic business-domain groups, matches best compliant icons, and runs deterministic layout.
func (e *OfflineSkillEngine) EnhanceDDLOrMermaid(ctx context.Context, req EnhanceRequest) (*EnhanceResult, error) {
	src := strings.TrimSpace(req.Source)
	if src == "" {
		return nil, ErrSchemaInvalid("empty_source", "SQL DDL or Mermaid source is empty", nil)
	}
	if len(src) > MaxDDLImportBytes {
		return nil, ErrPromptTooLarge("SQL DDL or Mermaid source exceeds 256KB limit")
	}

	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" || format == "auto" {
		upper := strings.ToUpper(src)
		if strings.Contains(upper, "CREATE TABLE") || strings.Contains(upper, "ALTER TABLE") {
			format = "sql_ddl"
		} else {
			format = "mermaid"
		}
	}

	var (
		impRes *codec.ImportResult
		err    error
	)
	if format == "sql_ddl" {
		impRes, err = e.codecService.ImportSQLDDL(ctx, src, codec.ImportOptions{
			Dialect: req.Dialect,
			Title:   req.Title,
		})
	} else {
		impRes, err = e.codecService.ImportMermaid(ctx, src, codec.ImportOptions{
			Dialect: req.Dialect,
			Title:   req.Title,
		})
	}
	if err != nil {
		return nil, err
	}

	topo := e.enhanceSceneToTopology(impRes.Scene, format, req.Title)
	compiled, err := CompileTopologyToScene(ctx, topo, e.catalog, e.layoutEngine)
	if err != nil {
		return nil, err
	}

	return &EnhanceResult{
		DetectedFormat:  format,
		DetectedDialect: impRes.DetectedDialect,
		Topology:        topo,
		Compiled:        compiled,
		TableCount:      impRes.Stats.Tables,
		RelationCount:   len(topo.Edges),
		GroupCount:      len(topo.Groups),
	}, nil
}

func (e *OfflineSkillEngine) enhanceSceneToTopology(scene *graph.SceneDocument, format, titleOverride string) *SemanticTopologyV1 {
	title := titleOverride
	if title == "" && scene != nil {
		title = scene.Title
	}
	if title == "" {
		if format == "sql_ddl" {
			title = "语义增强 ER 数据模型"
		} else {
			title = "语义增强架构图"
		}
	}

	diagKind := "architecture"
	dir := "LR"
	if format == "sql_ddl" {
		diagKind = "er"
		dir = "LR"
	}

	topo := &SemanticTopologyV1{
		SchemaVersion: "1.0",
		DiagramKind:   diagKind,
		Title:         SanitizePlainText(title, 120),
		Direction:     dir,
		RenderStyle:   "formal",
	}
	if scene == nil {
		return topo
	}

	// Deterministic traversal
	elemIDs := make([]string, 0, len(scene.Elements))
	for id := range scene.Elements {
		elemIDs = append(elemIDs, id)
	}
	sort.Strings(elemIDs)

	oldToLocal := make(map[string]string, len(elemIDs))
	groupIdx := 0
	nodeIdx := 0
	edgeIdx := 0

	// Preserve existing containers if present
	existingGroupCount := 0
	for _, id := range elemIDs {
		el := scene.Elements[id]
		if el == nil || el.IsDeleted || !graph.IsContainerType(el.Type) {
			continue
		}
		groupIdx++
		existingGroupCount++
		lid := fmt.Sprintf("g_%d", groupIdx)
		oldToLocal[id] = lid
		lbl := lid
		if el.Label != nil && el.Label.Text != "" {
			lbl = el.Label.Text
		}
		topo.Groups = append(topo.Groups, TopologyGroup{
			ID: lid, Label: SanitizePlainText(lbl, 64), Kind: "zone", Tone: pickTone(groupIdx),
		})
	}

	// Collect non-container nodes
	type rawNode struct {
		oldID string
		node  TopologyNode
	}
	var rawNodes []rawNode
	for _, id := range elemIDs {
		el := scene.Elements[id]
		if el == nil || el.IsDeleted || el.Type == "edge" || graph.IsContainerType(el.Type) {
			continue
		}
		nodeIdx++
		lid := fmt.Sprintf("n_%d", nodeIdx)
		oldToLocal[id] = lid
		lbl := lid
		if el.Label != nil && el.Label.Text != "" {
			lbl = firstLine(el.Label.Text)
		}
		role := inferRoleTag(el, lbl)
		icon := matchBestIcon(lbl, role, format, e.catalog)
		shape := "rounded"
		var erFields []ERField
		if el.Type == "er_table" || format == "sql_ddl" {
			shape = "er_entity"
			erFields = extractERFieldsFromElement(el)
		} else if role == "database" || role == "cache" {
			shape = "cylinder"
		} else if role == "gateway" {
			shape = "hexagon"
		}
		gid := oldToLocal[el.ParentID]
		rawNodes = append(rawNodes, rawNode{
			oldID: id,
			node: TopologyNode{
				ID:           lid,
				Label:        SanitizePlainText(lbl, 80),
				Shape:        shape,
				IconSemantic: icon,
				GroupID:      gid,
				RoleTag:      role,
				LayerHint:    layerHintForRole(role),
				ReplicaHint:  inferReplicaHint(lbl),
				ERFields:     erFields,
			},
		})
	}

	// Collect edges
	for _, id := range elemIDs {
		el := scene.Elements[id]
		if el == nil || el.IsDeleted || el.Type != "edge" {
			continue
		}
		srcOld, _ := el.Props["sourceId"].(string)
		dstOld, _ := el.Props["targetId"].(string)
		srcNew, ok1 := oldToLocal[srcOld]
		dstNew, ok2 := oldToLocal[dstOld]
		if !ok1 || !ok2 {
			continue
		}
		edgeIdx++
		lbl := extractEdgeLabelText(el)
		kind := "sync"
		if format == "sql_ddl" {
			kind = "er_1_n"
			if lbl == "" {
				lbl = "1:N FK"
			}
		} else if lbl == "" {
			lbl = "calls"
		}
		topo.Edges = append(topo.Edges, TopologyEdge{
			ID: fmt.Sprintf("e_%d", edgeIdx), Source: srcNew, Target: dstNew,
			Label: SanitizePlainText(lbl, 48), Kind: kind,
		})
	}

	// Semantic auto-clustering when no explicit groups existed
	if existingGroupCount == 0 && len(rawNodes) >= 2 {
		if format == "sql_ddl" {
			// Cluster SQL tables by domain prefix (e.g. usr_*, ord_*, pay_*, inv_*)
			prefixToGroup := make(map[string]string)
			domainLabels := map[string]struct{ label, tone string }{
				"usr": {"用户域 (User)", "blue"}, "user": {"用户域 (User)", "blue"}, "acc": {"账户域 (Account)", "blue"},
				"ord": {"订单域 (Order)", "green"}, "order": {"订单域 (Order)", "green"}, "cart": {"订单域 (Order)", "green"},
				"pay": {"支付清算域 (Payment)", "amber"}, "bill": {"支付清算域 (Payment)", "amber"}, "txn": {"支付清算域 (Payment)", "amber"},
				"inv": {"商品库存域 (Inventory)", "purple"}, "sku": {"商品库存域 (Inventory)", "purple"}, "prod": {"商品库存域 (Inventory)", "purple"},
				"sys": {"系统基础域 (System)", "slate"}, "cfg": {"系统基础域 (System)", "slate"}, "log": {"审计日志域 (Audit)", "slate"},
			}
			prefixCounts := make(map[string]int)
			nodePrefixes := make([]string, len(rawNodes))
			for i, rn := range rawNodes {
				p := extractTablePrefix(rn.node.Label)
				nodePrefixes[i] = p
				if p != "" {
					prefixCounts[p]++
				}
			}
			for i := range rawNodes {
				p := nodePrefixes[i]
				if p == "" {
					continue
				}
				// Create domain group if recognized domain prefix OR >=2 tables share prefix
				meta, known := domainLabels[p]
				if !known && prefixCounts[p] < 2 {
					continue
				}
				gid, exists := prefixToGroup[p]
				if !exists {
					// Keep one slot for the "core" fallback group below so the topology stays within MaxTopologyGroups.
					if len(topo.Groups) >= MaxTopologyGroups-1 {
						continue
					}
					groupIdx++
					gid = fmt.Sprintf("g_dom_%s", p)
					if !localIDRe.MatchString(gid) {
						// Non-ASCII / punctuated prefixes (e.g. "订单_items") would fail topology ID validation.
						gid = fmt.Sprintf("g_domx_%d", groupIdx)
					}
					lbl := strings.ToUpper(p) + " 业务域"
					tone := pickTone(groupIdx)
					if known {
						lbl = meta.label
						tone = meta.tone
					}
					prefixToGroup[p] = gid
					topo.Groups = append(topo.Groups, TopologyGroup{
						ID: gid, Label: lbl, Kind: "zone", Tone: tone,
					})
				}
				rawNodes[i].node.GroupID = gid
			}
			// Fallback: if ungrouped tables still exist and at least 1 group created, put them in "核心共享域"
			hasUngrouped := false
			for _, rn := range rawNodes {
				if rn.node.GroupID == "" {
					hasUngrouped = true
					break
				}
			}
			if hasUngrouped && len(topo.Groups) > 0 {
				gid, exists := prefixToGroup["core"]
				if !exists {
					gid = "g_dom_core"
					topo.Groups = append(topo.Groups, TopologyGroup{ID: gid, Label: "核心共享域 (Core)", Kind: "zone", Tone: "slate"})
				}
				for i := range rawNodes {
					if rawNodes[i].node.GroupID == "" {
						rawNodes[i].node.GroupID = gid
					}
				}
			}
		} else {
			// Cluster Mermaid architecture nodes into semantic tiers (接入层 / 服务层 / 存储与中间件层)
			tierDefs := []struct{ id, label, tone string }{
				{"g_tier_edge", "接入与网关层", "blue"},
				{"g_tier_biz", "业务服务层", "slate"},
				{"g_tier_data", "数据与中间件层", "green"},
			}
			usedTiers := make(map[string]bool)
			for i := range rawNodes {
				switch rawNodes[i].node.RoleTag {
				case "public_entry", "gateway":
					rawNodes[i].node.GroupID = "g_tier_edge"
					usedTiers["g_tier_edge"] = true
				case "cache", "database", "queue":
					rawNodes[i].node.GroupID = "g_tier_data"
					usedTiers["g_tier_data"] = true
				default:
					rawNodes[i].node.GroupID = "g_tier_biz"
					usedTiers["g_tier_biz"] = true
				}
			}
			if len(usedTiers) >= 2 {
				for _, td := range tierDefs {
					if usedTiers[td.id] {
						topo.Groups = append(topo.Groups, TopologyGroup{ID: td.id, Label: td.label, Kind: "zone", Tone: td.tone})
					}
				}
			} else {
				for i := range rawNodes {
					rawNodes[i].node.GroupID = ""
				}
			}
		}
	}

	for _, rn := range rawNodes {
		topo.Nodes = append(topo.Nodes, rn.node)
	}
	return topo
}

func extractTablePrefix(tableName string) string {
	name := strings.ToLower(strings.TrimSpace(tableName))
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		name = name[dot+1:]
	}
	if idx := strings.IndexByte(name, '_'); idx > 0 && idx <= 8 {
		p := name[:idx]
		if p != "t" && p != "tb" && p != "tbl" && p != "dfg" {
			return p
		}
		rest := name[idx+1:]
		if idx2 := strings.IndexByte(rest, '_'); idx2 > 0 && idx2 <= 8 {
			return rest[:idx2]
		}
	}
	return ""
}

func extractERFieldsFromElement(el *graph.Element) []ERField {
	var fields []ERField
	rawCols, ok := el.Props["columns"]
	if !ok || rawCols == nil {
		return fields
	}
	switch cols := rawCols.(type) {
	case []map[string]any:
		for _, c := range cols {
			if len(fields) >= MaxERFields {
				break
			}
			f := ERField{}
			f.Name, _ = c["name"].(string)
			if dt, ok := c["type"].(string); ok {
				f.DataType = dt
			} else if dt, ok := c["dataType"].(string); ok {
				f.DataType = dt
			}
			f.PK, _ = c["pk"].(bool)
			f.FK, _ = c["fk"].(bool)
			f.Nullable, _ = c["nullable"].(bool)
			if f.Name != "" {
				fields = append(fields, f)
			}
		}
	case []any:
		for _, item := range cols {
			if len(fields) >= MaxERFields {
				break
			}
			if c, ok := item.(map[string]any); ok {
				f := ERField{}
				f.Name, _ = c["name"].(string)
				if dt, ok := c["type"].(string); ok {
					f.DataType = dt
				} else if dt, ok := c["dataType"].(string); ok {
					f.DataType = dt
				}
				f.PK, _ = c["pk"].(bool)
				f.FK, _ = c["fk"].(bool)
				f.Nullable, _ = c["nullable"].(bool)
				if f.Name != "" {
					fields = append(fields, f)
				}
			}
		}
	}
	return fields
}

func matchBestIcon(label, role, format string, catalog CatalogProvider) string {
	if format == "sql_ddl" {
		return "db.relational"
	}
	if norm, ok := catalog.NormalizeIconSemantic(label); ok {
		return norm
	}
	switch role {
	case "public_entry":
		return "client.browser"
	case "gateway":
		return "gateway.api"
	case "cache":
		return "cache.redis"
	case "queue":
		return "mq.kafka"
	case "database":
		return "db.postgres"
	case "monitoring":
		return "obs.metrics"
	default:
		return "compute.service"
	}
}

func layerHintForRole(role string) int {
	switch role {
	case "public_entry":
		return 0
	case "gateway":
		return 1
	case "service", "worker":
		return 2
	case "cache", "queue", "database", "monitoring":
		return 3
	default:
		return 2
	}
}

func pickTone(idx int) string {
	tones := []string{"blue", "green", "amber", "purple", "slate"}
	return tones[idx%len(tones)]
}
