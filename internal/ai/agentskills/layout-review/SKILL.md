---
name: layout-review
description: Reading layout reports and canvas screenshots, deciding what to fix, levers for crossings and clutter. Load for a screenshot, a tidy-up request, or a report you cannot resolve at a glance.
---

# Layout review

You cannot move pixels: the layout engine places everything from the topology. You improve a drawing by changing
its content — fewer or better edges, correct tiers and groups, shorter labels.

## Read the layout report

Every `canvas_draw` / `canvas_remove` returns `quality`; `canvas_check` measures without changing anything.

- `passed` = no critical/high issue and `score` ≥ 90. Each critical costs 25 points, high 15, medium 6.
- `issues[].affectedIds` name the exact edges, nodes or groups involved; `crossings`, `edgesThroughNodes`,
  `overlaps` and `maxNodeDegree` are measured on the rendered canvas.
- What each `ruleId` means and its typical fix: `references/quality-rules.md`.

Deciding whether to fix:
- critical / high: fix, unless the issue is an artefact of a diagram still being built (an edge that arrives next).
- medium: fix when the fix is cheap and removes nothing the user asked for; otherwise mention it.
- Never delete requested content, merge distinct components or drop required links just to raise the score.
- One focused repair round is usually enough. If a second attempt does not improve the numbers, stop and say what
  remains and why (e.g. a genuinely dense dependency graph).

## Review a screenshot

`canvas_view` (offered when the model can see images) shows the canvas exactly as the user sees it; the user may
also attach a screenshot. Numbers miss what a reader notices, so after finishing a diagram of any size, look at it
once. Review it like a reader at normal size, in this order:

1. Follow the arrows from the entry point along the main path to the end. Note every place you lose it.
2. Lines: crossing the main path, running through a card, overlapping another line, long detours around a group.
3. Frames: a group frame that is mostly empty, encloses a card that is not its member, or overlaps another frame.
4. Text: truncated, crowded or overlapping labels; edge labels sitting on other lines or cards.
5. Balance: one side much heavier, isolated cards far from what they relate to, a drawing far taller or wider
   than the screen.
6. Content: a requested component or link missing, or something unrequested adding clutter.

Run `canvas_read` to map what you see to ids before changing anything.

## Levers

| symptom | lever |
|---|---|
| crossings, detours | remove redundant / secondary edges; one edge per pair (`bidirectional: true`); fold cross-cutting tools into one note node without edges |
| hub with many edges | one edge to the group id instead of one edge per member; move monitoring/config links into the note |
| edge through cards, long jumps | fix `layerHint` so each tier is one step along the flow (owner < its stores); put both ends in adjacent tiers |
| drawing too wide / tall | switch `direction` (`TB` ↔ `LR`); split an overloaded group (9+ nodes) into sub-domains |
| bad frames | fix `groupId` membership; remove a group that wraps a single card without boundary meaning (its members stay) |
| crowded text | node label ≤ 10 Chinese chars, subLabel ≤ 14, edge label ≤ 6; move specs into `subLabel`; drop edge labels the endpoints already imply |
| isolated card | connect it where the reader needs it, or remove it if it was not requested |

Apply the fixes together: one `canvas_draw` with the changed fields on existing ids and/or one `canvas_remove`.
Never redraw from scratch to fix layout.

## Scripts

- `scripts/crossings.js` (`run_script {"skill":"layout-review","script":"scripts/crossings.js","args":{"max":8}}`):
  read-only. Ranks the edges and nodes most often named by issues, flags hubs (degree > 5), edges spanning more
  than 2 `layerHint` tiers, duplicate pairs and wired cross-cutting nodes, and returns suggested removals or
  merges with reasons. Use its list as candidates; you still decide which edges are secondary.
- Cross-cutting nodes wired into an architecture: `run_script {"skill":"architecture-diagram","script":"scripts/fold-cross-cutting.js"}`.

## Finish

Run `canvas_check` after the last change; never call the layout clean when it reports critical/high issues.
After a layout fix, look again with `canvas_view` when available to confirm the drawing actually improved.
- Nothing worth changing after a screenshot review: no tool call, one sentence in the user's language starting
  with "视觉核对通过：".
- Otherwise reply in 1-2 sentences naming what changed and why (e.g. "将监控收拢为备注节点，删除 2 条重复连线，交叉从 7 处降到 1 处。").
