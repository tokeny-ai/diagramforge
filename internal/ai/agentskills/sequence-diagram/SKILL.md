---
name: sequence-diagram
description: Sequence / interaction diagrams: participants, ordered messages, sync calls vs async events and responses. Load before drawing or editing a sequence diagram.
---

# Sequence diagrams

A sequence diagram answers "who calls whom, in what order". The engine draws participants as columns with
lifelines and stacks messages top to bottom; it has no groups and no layout report rules for crossings.

## Participants

- `diagramKind: "sequence"`. Nodes are participants, placed left to right in the order of the `nodes` array:
  the initiator first (用户 / 客户端), then each participant in the order it first takes part.
- Keep it to about 3-8 participants; merge internal modules the reader does not need into their service.
- Label = role or system (≤ 10 chars, e.g. "订单服务"), `subLabel` = tech if useful ("Spring Boot").
  `iconSemantic` helps: `client.user`, `client.mobile`, `gateway.api`, `compute.service`, `cache.redis`,
  `mq.kafka`, `db.mysql`, `security.auth` (full list: `read_skill {"name":"architecture-diagram","file":"references/icons.md"}`).

## Messages

- Edges are messages; their order in the `edges` array is the time order, top to bottom.
- `label` = the message name, short (≤ 8 chars): "提交订单", "校验库存", "返回 token".
- Request: `kind: "sync"`, solid. Response / return value: `style: "dashed"`, from callee back to caller — unlike
  architecture diagrams, return messages are meaningful here, but draw them only where the result matters.
- Fire-and-forget event: `kind: "async"` (dashed), e.g. 订单服务 → Kafka "下单事件".
- Avoid self-messages (source = target); fold internal processing into the next message's label or a subLabel.
- Alternative or error paths: draw the main success path; add an error message only when the user asks about
  failure handling, labelled with its condition ("库存不足").

## Building and editing

- Up to about 25 messages fit one `canvas_draw`; continue in a second call for longer interactions, appending
  messages in time order.
- Merging by id keeps the existing order, so a new message lands at the end. To insert a message in the middle
  or reorder participants, redraw the whole sequence with `replace: true` (same ids, new order).
- Ids: participants `p_user`, `p_order`; messages `m01`, `m02`, ... so the order stays readable.

## Finish

Run `canvas_check` after the last change; report anything it flags. Reply in 1-2 sentences in the user's
language (e.g. "已绘制下单时序图：5 个参与方、12 条消息，库存扣减通过 Kafka 异步通知。").
