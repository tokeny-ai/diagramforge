---
name: flowchart
description: Business processes, approval flows and swimlane (cross-role) flows: shapes, branches, lanes, closing every path. Load before drawing or extending a flowchart or swimlane.
---

# Flowcharts and swimlanes

A flowchart answers "what happens next?". Every path from the start must reach an end, and every decision must
say which way each branch goes.

## Choose the form

- `diagramKind: "flowchart"`, `direction: "TB"` for a single actor or a system flow.
- `diagramKind: "swimlane"` when the question is who does what (申请人 / 部门经理 / 财务 / 系统): 2-5 groups
  with `kind: "swimlane"`, every node's `groupId` set to its lane, lanes listed in the order they first act.
- Very long linear flows read better as `direction: "LR"`; keep TB when there are many branches.

## Shapes and tones

Leave `iconSemantic` empty on all flowchart nodes — the shape carries the meaning.

| step | shape | tone | label example |
|---|---|---|---|
| start | `stadium` | `blue` | 提交申请 / 开始 |
| end | `stadium` | `emerald` | 流程结束 / 归档 |
| decision | `diamond` | `amber` | 金额>5万？ |
| input / output | `parallelogram` | `cyan` | 填写报销单 |
| process step | `rounded_rect` | `indigo` or `blue` | 经理审批 |
| document / form | `document` | `slate` | 生成凭证 |
| data store | `cylinder` | `emerald` | 写入台账 |

- Labels are verb phrases ≤ 10 Chinese chars; put the rule or the system in `subLabel` ("OA 系统", "3 个工作日内").
- A decision is a short question. It needs at least 2 outgoing edges, each labelled with its condition
  ("是"/"否", "通过"/"驳回", "≤5万"/">5万").
- Reject, retry and rollback edges use `style: "dashed"` and point back to the step that is redone.
- Every non-end step has an outgoing edge. Converge terminal branches on one end node (two at most, e.g.
  "审批通过" and "已驳回"); a step with no way forward is a defect.
- Edge labels only where they carry information: branch conditions and hand-offs between lanes ("提交", "退回").

Example decision with branches:
```json
{"nodes":[{"id":"d_amount","label":"金额>5万？","shape":"diamond","tone":"amber"}],
 "edges":[{"id":"e_big","source":"d_amount","target":"s_cfo","label":"是"},
          {"id":"e_small","source":"d_amount","target":"s_finance","label":"否"}]}
```

## Build it up

- First call: title, kind, direction, lanes, the start node and the main (happy) path to the end.
- Later calls: decisions' alternative branches, exception and rollback paths, notes. Reference existing ids.
- Keep each `canvas_draw` around 25 nodes or fewer; never resend unchanged nodes.
- During the build an unfinished branch may show `FLOW_DEAD_END_STEP` — expected until its next step is drawn.

## Check

After the content is complete, run `scripts/check-flow.js` (`run_script {"skill":"flowchart","script":"scripts/check-flow.js"}`).
It lists missing start/end, decisions with fewer than 2 or unlabelled branches, dead ends, nodes not reachable
from the start, nodes that never reach an end, and swimlane nodes without a lane. Fix what it lists in one
`canvas_draw` (add the missing edge or end node; reuse ids).

The layout report flags the same defects as `FLOW_*` / `SWIMLANE_*` rules (critical/high — always fix). Crossings
in flowcharts usually come from rollback edges; keep them dashed and point them at the nearest earlier step.
For rule meanings: `read_skill {"name":"layout-review","file":"references/quality-rules.md"}`.

## Finish

Run `canvas_check` after the last change; report remaining issues honestly. Reply in 1-2 sentences in the user's
language (e.g. "已绘制报销审批泳道图：4 个角色、2 处金额判断，驳回分支回到申请人修改。").
