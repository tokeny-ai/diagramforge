# iconSemantic catalog

Use these ids for a node's `iconSemantic`. Ids must match `^[a-zA-Z0-9._-]{0,48}$`; anything not listed falls
back by keyword to a generic service icon, so prefer an exact id. Leave `iconSemantic` empty on flowchart
control shapes (stadium, diamond, parallelogram) and on note nodes.

## Client & entry
| id | use for |
|---|---|
| `client.user` | 用户、运营人员、外部角色 |
| `client.browser` | Web 前端、浏览器、H5 |
| `client.mobile` | App、小程序 |
| `client.desktop` | 桌面客户端 |
| `client.iot` | IoT 设备、传感器、网关终端 |
| `client.terminal` | CLI、运维终端 |

## Network & gateway
| id | use for |
|---|---|
| `gateway.api` | API 网关（Kong / APISIX / Spring Cloud Gateway） |
| `gateway.lb` | 负载均衡（SLB / Nginx / HAProxy） |
| `gateway.cdn` | CDN |
| `gateway.waf` | WAF、Web 防火墙 |
| `gateway.dns` | DNS |
| `gateway.mesh` | 服务网格（Istio / Envoy） |
| `gateway.ingress` | Ingress 控制器 |

## Compute & services
| id | use for |
|---|---|
| `compute.service` | 业务微服务、应用服务 |
| `compute.worker` | 异步任务、消费者、Worker |
| `compute.function` | Serverless 函数 |
| `compute.container` | 容器 |
| `compute.vm` | 虚拟机、云主机、物理服务器 |
| `compute.cluster` | 计算集群 |
| `compute.batch` | 批处理作业 |

## Storage & databases
| id | use for |
|---|---|
| `db.mysql` | MySQL / MariaDB |
| `db.postgres` | PostgreSQL / Kingbase |
| `db.sqlite` | SQLite |
| `db.relational` | 其他关系库（达梦、Oracle、SQL Server） |
| `db.nosql` / `db.document` | MongoDB 等文档 / NoSQL |
| `db.graph` | 图数据库 |
| `db.timeseries` | 时序库（InfluxDB / TDengine） |
| `db.vector` | 向量库（Milvus / pgvector） |
| `db.warehouse` | 数仓（ClickHouse / Doris） |
| `db.object` | 对象存储（OSS / S3 / MinIO）、分布式存储 |

## Cache & messaging
| id | use for |
|---|---|
| `cache.redis` | Redis 缓存 |
| `cache.memory` | 本地 / Memcached 缓存 |
| `mq.kafka` | Kafka |
| `mq.rabbitmq` | RabbitMQ |
| `mq.queue` | 通用消息队列（RocketMQ 等） |
| `mq.bus` | 事件总线 |
| `mq.stream` | 流（Pulsar 等） |

## AI & data
| id | use for |
|---|---|
| `ai.llm` / `ai.model` | 大模型、推理服务 |
| `ai.agent` | 智能体、编排器 |
| `ai.embedding` | 向量化模型 |
| `ai.rag` | RAG 检索 |
| `data.etl` | ETL、数据同步 |
| `data.lake` | 数据湖、湖仓 |
| `data.bi` | BI、报表 |
| `data.search` | 搜索引擎（Elasticsearch） |

## Security
| id | use for |
|---|---|
| `security.auth` | 统一认证、SSO、OAuth2 |
| `security.iam` | IAM、权限 |
| `security.kms` | KMS、加密机 |
| `security.vault` | 密钥 / 凭据管理 |
| `security.firewall` | 防火墙 |
| `security.cert` | 证书、TLS |

## Observability & DevOps
| id | use for |
|---|---|
| `obs.metrics` | 指标监控（Prometheus） |
| `obs.logs` | 日志（ELK / Loki） |
| `obs.trace` | 链路追踪（SkyWalking / Jaeger / OTel） |
| `obs.alert` | 告警 |
| `obs.dashboard` | 监控大盘（Grafana） |
| `devops.git` | 代码仓库 |
| `devops.ci` | CI 流水线 |
| `devops.cd` | 发布、灰度 |
| `devops.registry` | 镜像仓库（not 服务注册中心） |

Observability icons belong in the cross-cutting note in most diagrams; draw them as nodes only when the
diagram is about observability itself.

## Kubernetes
`k8s.pod`, `k8s.deploy`, `k8s.svc`, `k8s.ing`, `k8s.sts`, `k8s.cm`, `k8s.secret`, `k8s.pvc`, `k8s.node`, `k8s.ns`
are canonical. Also available: `k8s.pv`, `k8s.ds`, `k8s.job`, `k8s.cronjob`, `k8s.hpa`, `k8s.master`, `k8s.etcd`,
`k8s.api`, `k8s.sched`, `k8s.kubelet`, `k8s.k-proxy`, `k8s.c-m`, `k8s.netpol`, `k8s.rbac`.

## Business
| id | use for |
|---|---|
| `biz.order` | 订单 |
| `biz.payment` | 支付、账务 |
| `biz.user` | 用户中心 |
| `biz.inventory` | 库存 |
| `biz.notification` | 通知、消息推送 |
| `biz.approval` | 审批 |
| `biz.document` | 文档、报表 |

## Vendor aliases
These are accepted and mapped to the ids above: `aliyun.ecs`, `aliyun.rds`, `aliyun.oss`, `aliyun.slb`,
`aliyun.rocketmq`, `aliyun.redis`, `aws.ec2`, `aws.lambda`, `aws.rds`, `aws.s3`, `aws.sqs`, `aws.sns`, `aws.alb`,
`aws.elb`, `aws.apigateway`, `aws.elasticache`, `aws.dynamodb`, `aws.cloudfront`, `gcp.gce`, `gcp.cloudsql`,
`gcp.gcs`, `azure.vm`, `azure.sql`, `azure.blob`, and product names `nginx`, `haproxy`, `envoy`, `mysql`,
`postgres`, `mongodb`, `elasticsearch`, `clickhouse`, `milvus`, `redis`, `kafka`, `rabbitmq`, `rocketmq`,
`pulsar`, `prometheus`, `grafana`, `jaeger`, `opentelemetry`, `elk`, `loki`. Put the vendor/product name in
`subLabel` as well so the reader sees it.
