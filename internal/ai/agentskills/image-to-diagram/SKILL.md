---
name: image-to-diagram
description: Rebuilding a diagram from a picture the user sent (whiteboard photo, screenshot, hand sketch, slide). Load when an attached image shows a diagram to recreate or digitize.
---

# Rebuild a diagram from an image

The user wants the picture turned into an editable diagram on the canvas. Faithfulness comes first: reproduce
what the picture says, not what you think the system should look like. Improve only what the user asks you to.

## Read the picture before drawing

Work through the image systematically and note, in your own working notes:

1. **Kind**: architecture / network topology, flowchart or swimlane, sequence diagram, ER model, mind map, UML.
   Load that kind's skill too (e.g. `architecture-diagram`, `flowchart`) for shapes and conventions.
2. **Every box or shape**: its text exactly as written (keep the user's language, abbreviations and casing;
   do not translate), any second line (put it in `subLabel`), and its shape when it carries meaning
   (diamond = decision, cylinder = database, stadium = start/end, document, cloud).
3. **Boundaries**: frames, dashed regions, lanes or colored areas that enclose boxes become groups (`zone`,
   `vpc`, `cluster`, `swimlane`, `boundary`) with their title; note which boxes sit inside each.
4. **Arrows**: source → target, direction (arrowhead), label text, dashed vs solid, bidirectional.
   Lines without arrowheads in a flow still get the reading direction.
5. **Reading direction**: left→right (`LR`) or top→bottom (`TB`); which boxes are in the same row or column
   (same `layerHint`, counting along the flow from 0).
6. Anything you cannot read: keep a placeholder label such as `（无法辨认）` rather than inventing text.

For a dense picture, go region by region (top-left to bottom-right, or lane by lane) so nothing is skipped.
Count the boxes and arrows you found; you will compare the count at the end.

## Draw it

- Use short stable ids (`gw`, `order_svc`, `db_order`); labels carry the real text.
- Build in a few `canvas_draw` calls of moderate size: groups and the main path first, then branches and the
  remaining boxes, then the remaining arrows. Use `replace: true` only if the user wants the current canvas
  replaced; otherwise ask yourself whether the new diagram should sit next to existing content.
- Match the picture's structure: same grouping, same direction, same branch order. The layout engine places
  everything; you control order and tiers through groups, `layerHint` and `direction`.
- Icons (`iconSemantic`) for architecture boxes when the role is clear from the text or symbol.

## Check against the picture

1. `canvas_read`: compare box and arrow counts with your notes; add anything missing.
2. `canvas_view` (when available): look at the rendered canvas next to the user's image. Check that every
   label matches, arrows point the same way, and grouping is the same. Fix differences with one more
   `canvas_draw` / `canvas_remove`.
3. `canvas_check` for layout quality; fix crossings only by means that keep the picture's content
   (see `layout-review`).

## Finish

Reply in 1-2 sentences in the user's language: what was rebuilt (e.g. "已按图片还原 14 个组件、3 个分区和 17 条连线"),
and anything you could not read or had to guess.
