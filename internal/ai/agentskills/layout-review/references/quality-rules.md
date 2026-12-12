# Quality rules

The layout report (`canvas_draw`, `canvas_remove`, `canvas_import`, `canvas_check`) starts at score 100 and
subtracts 25 per critical, 15 per high and 6 per medium issue. `passed` = no critical/high issue and score ≥ 90
(so two medium issues also fail). `affectedIds` use your topology ids.

## Structure

| ruleId | severity | applies to | meaning | typical fix |
|---|---|---|---|---|
| `DIAG_ORPHAN_NODE` | high | all kinds except wireframe (note nodes exempt) | a node has no edge at all (an edge to its group counts) | connect it where the reader needs it, remove it, or make it a note if it is commentary |
| `DIAG_DISCONNECTED` | medium | ≥ 4 nodes; not er / uml / wireframe | the drawing splits into several unconnected sub-graphs | add the missing link between the parts, or remove the stray part |
| `FLOW_DIAMOND_SINGLE_BRANCH` | critical | flowchart, swimlane | a decision (diamond) has fewer than 2 outgoing edges | add the missing branch ("否" / "驳回"), or turn it into a process step |
| `FLOW_DIAMOND_UNLABELED_EDGE` | high | flowchart, swimlane | a decision branch has no condition label | label every branch: "是"/"否", "通过"/"驳回", "≤5万"/">5万" |
| `FLOW_DEAD_END_STEP` | critical | flowchart, swimlane (≥ 3 nodes) | a step has incoming but no outgoing edge and is neither a stadium nor labelled as an end (结束/完成/归档/关闭/end ...) | connect it to the next step, the end stadium, or back to a retry step |
| `FLOW_MISSING_START` | medium | flowchart, swimlane (≥ 3 nodes) | no node without incoming edges starts the flow | add a start `stadium` (tone blue) |
| `FLOW_MISSING_END` | high | flowchart, swimlane (≥ 3 nodes) | no end: no stadium or end-labelled node with incoming and no outgoing edges | add an end `stadium` (tone emerald) and join the terminal branches to it |
| `SWIMLANE_MISSING_LANES` | high | swimlane | fewer than 2 groups of kind `swimlane` | create one lane group per role / department (2-5) |
| `SWIMLANE_UNGROUPED_NODE` | high | swimlane | a node has no `groupId` | assign it to the lane of the role that performs it |
| `ER_EMPTY_FIELDS` | high | er | an `er_entity` has no `erFields` | add the pk, fk and core business columns |

## Layout (measured on the rendered canvas)

| ruleId | severity | applies to | meaning | typical fix |
|---|---|---|---|---|
| `LAYOUT_EDGE_CROSSING` | medium; high when crossings > max(2, edges / 5) | not sequence / mindmap / wireframe | connectors cross; the message names the edges with the most crossings | remove or merge those edges, fold cross-cutting tools into the note, make `layerHint` monotonic along the main flow |
| `LAYOUT_EDGE_THROUGH_NODE` | high | not sequence / mindmap / wireframe | a connector runs through an unrelated card | drop the non-essential long edge, fold cross-cutting links into the note, or fix `layerHint` / `groupId` so the endpoints are adjacent |
| `LAYOUT_HUB_OVERLOAD` | medium for degree 6-7; high for 8+ | not er / uml / sequence / mindmap / wireframe | a node has 6 or more edges ("spider web") | one edge to the group id instead of one per member; move monitoring/config links into the note; drop secondary edges |
| `LAYOUT_EDGE_DENSE` | high | ≥ 6 nodes; not er / uml / sequence / mindmap / wireframe | edges > 1.5 × nodes | keep the main path and key dependencies (target ≤ 1.25 × nodes); remove duplicate, return and cross-cutting edges |
| `LAYOUT_NODE_OVERLAP` | medium for 1 overlap; high for 2+ | all | rendered cards touch or overlap | reduce an over-dense group, split it into sub-groups, remove redundant cross-tier edges |
| `LAYOUT_LABEL_LONG` | medium | all (note nodes exempt) | node labels longer than 20 characters | shorten to ≤ 10 Chinese chars and move specs into `subLabel` |
| `LAYOUT_GROUP_OVERLOAD` | medium | all | a group holds 9 or more nodes | split it into balanced sub-groups (nested ≤ 3 levels) or move peripheral nodes out |
| `ARCH_PUBLIC_DB` | medium (in the layout report) | architecture | a public entry connects directly to a database | route through a gateway / service; physical network topologies may ignore it |

## Architecture audit (`canvas_audit`, separate from the layout score)

| ruleId | severity | meaning |
|---|---|---|
| `ARCH_PUBLIC_DB` | critical | public entry directly connected to a database |
| `ARCH_SPOF` | high | a key node (gateway, database, ...) has no redundancy |
| `ARCH_CYCLE_DEP` | high | services depend on each other in a cycle |
| `ARCH_MISSING_LB` | high | an entry talks to several service instances without a load balancer |
| `ARCH_UNSECURED_GATEWAY` | high | a gateway declares no auth / WAF / rate limiting and no auth component exists |
| `ARCH_MISSING_CACHE` | medium | a core service hits the database without a cache |
| `ARCH_MISSING_OBSERVABILITY` | medium | 3+ backend components and nothing for monitoring (a note labelled "可观测性" counts) |
| `ARCH_ORPHAN_NODE` | info | a node without edges |

Audit findings are design advice: report them, and change the diagram only when the user asks for the
improvement.
