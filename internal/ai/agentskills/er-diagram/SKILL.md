---
name: er-diagram
description: Data models, database tables, columns and relationships (ER diagrams). Load before designing, drawing or changing an ER / table model by hand.
---

# ER diagrams

An ER diagram shows which tables exist, their keys, and how they reference each other. Pasted SQL DDL or a
Mermaid `erDiagram` is imported, not retyped: `read_skill {"name":"import-mermaid-ddl"}`.

## Entities

- `diagramKind: "er"`, `direction: "LR"` (or `"TB"` for deep parent→child chains).
- One node per table: `shape: "er_entity"`, `label` = the physical table name (`ord_orders`), `subLabel` = its
  business meaning in the user's language ("订单"). Optional `iconSemantic`: `db.mysql`, `db.postgres`, `db.relational`.
- `erFields`: `{"name","dataType","pk","fk"}`. Every table has a primary key (`pk: true`); every column
  referencing another table has `fk: true`. At most 40 fields per table — show keys and the business columns that
  explain the model (typically 4-12); drop audit columns (created_by, updated_at, deleted) unless asked.
- Types follow the user's database (`BIGINT`, `VARCHAR(64)`, `DECIMAL(12,2)`, `TIMESTAMP`, `JSONB`).

## Relationships

- Edge `source` = the referenced table (the "one" side holding the pk), `target` = the table holding the fk.
- `kind`: `er_1_n` (one-to-many), `er_1_1` (one-to-one), `er_n_m` (many-to-many). Never `sync`/`async` here.
- Many-to-many: draw the join table with two `er_1_n` edges when it has its own columns or is a real table
  (`user_roles`); use a direct `er_n_m` edge only for a conceptual model.
- Edge label: a short verb ≤ 6 chars ("下单", "包含", "支付") or omit it.
- Every table should be connected; a table without any relationship is flagged as an orphan. If it is truly
  standalone (config, dictionary tables), say so in the reply rather than inventing a relationship.

```json
{"nodes":[{"id":"t_users","label":"usr_accounts","subLabel":"用户","shape":"er_entity",
           "erFields":[{"name":"id","dataType":"BIGINT","pk":true},{"name":"email","dataType":"VARCHAR(128)"}]},
          {"id":"t_orders","label":"ord_orders","subLabel":"订单","shape":"er_entity",
           "erFields":[{"name":"id","dataType":"BIGINT","pk":true},{"name":"user_id","dataType":"BIGINT","fk":true}]}],
 "edges":[{"id":"r_user_orders","source":"t_users","target":"t_orders","kind":"er_1_n","label":"下单"}]}
```

## Groups and size

- Beyond about 8 tables, group by business domain with `kind: "zone"` groups (用户域、订单域、商品域、支付域);
  give each domain a tone. Tables referencing across domains stay in their own domain.
- Entities with fields are tall: keep each `canvas_draw` to about 15 tables. Draw the core domain first, then
  neighbouring domains referencing existing table ids.

## Check

Run `scripts/check-er.js` (`run_script {"skill":"er-diagram","script":"scripts/check-er.js"}`) when the model is
complete: it reports tables without pk or fields, fk columns with no relationship edge (with a suggested
source/target), relationship edges that are not `er_*`, and isolated tables. Fix in one `canvas_draw`.
The layout report adds `ER_EMPTY_FIELDS` and `DIAG_ORPHAN_NODE`; crossing and hub rules are relaxed for ER.

## Finish

Run `canvas_check` after the last change; report remaining issues honestly. Reply in 1-2 sentences in the user's
language (e.g. "已绘制电商核心 ER 模型：用户、订单、商品、支付 4 个域共 12 张表。").
