---
name: import-mermaid-ddl
description: Turning pasted Mermaid (flowchart, sequence, er, class, state) or SQL CREATE TABLE DDL into a diagram with canvas_import, then polishing it. Load when the user pastes such source.
---

# Importing Mermaid and SQL DDL

The importer parses the source exactly, groups it semantically and lays it out. It is faster and more faithful
than retyping the content into `canvas_draw`, and it handles large inputs that would not fit in one draw call.

## Recognise the source

- Mermaid: starts with `flowchart` / `graph` (with `TD`, `LR`, ...), `sequenceDiagram`, `erDiagram`,
  `classDiagram`, `stateDiagram` / `stateDiagram-v2`.
- SQL DDL: contains `CREATE TABLE` (optionally `ALTER TABLE ... FOREIGN KEY ... REFERENCES`); MySQL, PostgreSQL
  and SQLite syntax (backticks, quoted identifiers, schema prefixes) are understood. DDL becomes an ER diagram
  with tables grouped by name prefix / domain.
- Other Mermaid types (mindmap, gantt, C4, journey) are not imported: draw them with `canvas_draw` using the
  matching skill (`mindmap`, `architecture-diagram`, ...).

## Import

- Call `canvas_import {"source": "<the pasted text, verbatim>", "title": "<optional>"}`. Pass the user's text as
  is: no reformatting, no translation, no dropping lines. Strip only surrounding markdown fences and prose.
- Limit: 256 KB of source.
- `canvas_import` replaces the working diagram. If the canvas holds other work and the user wants the imported
  part added to it, a small source (≤ ~25 elements) can be redrawn with `canvas_draw` into the existing
  diagram instead; for a large one, import and say that it replaced the previous content.
- On a parse error, fix only unambiguous slips (missing diagram header, full-width quotes or arrows such as
  `——>`, a stray markdown fence) and retry once; otherwise tell the user the line the error points at.

## Polish (only what helps)

The import result is a normal diagram: edit it by id, never redraw it.

- Group labels: rename prefix-based groups to business names in the user's language (`ord` → "订单域").
- For DDL, run `run_script {"skill":"er-diagram","script":"scripts/check-er.js"}`: foreign keys declared without
  `REFERENCES` produce no relationship edge — add the edges it suggests (`er_1_n`, source = referenced table).
- For flowcharts from Mermaid, `run_script {"skill":"flowchart","script":"scripts/check-flow.js"}` shows missing
  end nodes or unlabelled decision branches; fix them only if the user wants a cleaned-up flow, since the
  source is theirs.
- Read the layout report like any other; for crossings and hubs see `read_skill {"name":"layout-review"}`.

## Finish

Run `canvas_check` after the last change. Reply in 1-2 sentences in the user's language with what was imported
(e.g. "已导入 18 张表并按用户、订单、商品 3 个域分组，补充了 2 条缺失的外键关系。").
