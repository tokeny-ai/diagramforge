---
name: review-markup
description: Marking up a diagram like a reviewer — circles, underlines, highlighter, cross-outs, ticks, sticky notes, remarks, stamps — and erasing marks. Load when the user asks to review, critique, annotate, highlight, mark, circle, point out problems, or erase marks/ink.
---

# Review markup

`canvas_annotate` draws on top of the diagram without changing it, the way a reviewer uses a pen.
`canvas_erase` is the eraser. Use markup when the user wants feedback, emphasis or explanations on an
existing diagram; change the diagram itself (`canvas_draw` / `canvas_remove`) only when they ask for a fix.

## Marks

Every mark points at element ids from `canvas_read` (nodes, groups or edges); several targets share one mark
drawn around all of them. Marks follow their targets when the layout changes and disappear with them.

| kind | looks like | use for |
| --- | --- | --- |
| `circle` | hand-drawn red ring around the targets | the one thing to look at: a risk, a bottleneck |
| `underline` | wavy line under the targets | a name or term worth noticing |
| `highlight` | translucent highlighter band | emphasis, a path or area to read first |
| `strike` | line through the targets | something to remove or that is wrong |
| `check` | tick at the top-right corner | reviewed / correct / done |
| `note` | sticky note with an arrow to the targets | an explanation or suggestion (≤ 80 chars) |
| `text` | coloured remark above the targets | a short label such as "瓶颈" or "待确认" |
| `stamp` | one emoji (✅ ❗ ⭐ 👍 ❓ 🔥) | quick verdicts on many items |

Brushes: `pen` (default, red, 3 px), `pencil` (thin slate, for quieter remarks), `highlighter` (yellow,
translucent). `color` takes `#RRGGBB`; keep one meaning per colour (e.g. red = problem, green = good).

## How to review

1. `canvas_read` for the ids; `canvas_audit` when the user asks for architecture problems.
2. Put one mark per finding, the most important ones first: `circle` + `note` for problems with an
   explanation, `check` or a ✅ stamp for what is fine, `strike` for what should go.
3. Keep it readable: at most ~8 notes; put several findings on the same element into one note.
4. Look at the result with `canvas_view` when available; notes sit to the right of their targets.
5. Reply with the findings in 2-4 short lines in the user's language.

## Erasing

- `canvas_erase {"ids": ["mark_2"]}` removes one mark; `{"targets": ["api"]}` all marks on an element;
  `{"all": true}` every mark of this run.
- Marks from earlier runs, stamps and the user's own pen/highlighter strokes are listed by `canvas_read` as
  `userInk`. Erase them only when the user asks: by id, or with `{"all": true, "includeUserInk": true}`
  when they want the canvas cleaned of all ink.
