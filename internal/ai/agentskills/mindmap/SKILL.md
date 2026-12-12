---
name: mindmap
description: Mind maps and topic trees (knowledge outlines, brainstorming, feature breakdowns). Load before drawing or extending a mind map.
---

# Mind maps

A mind map is a tree: one central topic, a handful of main branches, short sub-topics. The engine lays it out as
a balanced left/right tree and colours each main branch.

## Structure

- `diagramKind: "mindmap"`. The root is the first node without incoming edges; make it the first node too.
- Edges go parent → child; every node except the root has exactly one parent. No cross-links, no edge labels,
  no groups. A node without a parent is attached under the root automatically — connect it explicitly instead.
- Shape: 4-7 main branches, 2-6 sub-topics each, depth 3 (root → branch → sub-topic), a fourth level only for a
  few leaves that need it. Prefer splitting a crowded branch over a fifth level.
- Labels are short phrases: root ≤ 10 Chinese chars, branches ≤ 8, leaves ≤ 12. Detail goes into `subLabel`
  sparingly. Parallel branches use parallel wording ("目标 / 范围 / 风险 / 里程碑").
- Leave `shape`, `tone` and `iconSemantic` empty unless the user asks for specific styling; the engine styles
  branches by itself.

```json
{"diagramKind":"mindmap","title":"产品发布计划",
 "nodes":[{"id":"root","label":"产品发布计划"},{"id":"b_goal","label":"目标"},{"id":"b_risk","label":"风险"},
          {"id":"l_goal_1","label":"首月 1 万用户"}],
 "edges":[{"id":"e1","source":"root","target":"b_goal"},{"id":"e2","source":"root","target":"b_risk"},
          {"id":"e3","source":"b_goal","target":"l_goal_1"}]}
```

## Building and editing

- First call: root and all main branches (so the balance is decided once), then sub-topics branch by branch in
  later calls, about 25 nodes per call.
- Ids that encode the path (`b_goal`, `l_goal_1`) make later edits easy. To move a sub-topic, update its single
  incoming edge's `source`, or remove the edge and add a new one — never leave it with two parents.
- When converting an outline or a pasted list, keep the user's hierarchy and wording; shorten only overly long items.

## Finish

Run `canvas_check` after the last change. Reply in 1-2 sentences in the user's language (e.g.
"已生成产品发布计划思维导图：5 个主分支、22 个要点。").
