// check-flow.js — structural check of the flowchart / swimlane on the canvas (read-only).
//
// args: none.
// returns: { ok, diagramKind, starts: [ids], ends: [ids], problems: [{code, ids, message}] }
// codes: no_start, no_end, diamond_branches, diamond_unlabeled, dead_end, isolated, unreachable,
//        no_path_to_end, swimlane_lanes, swimlane_ungrouped, flow_icon

const d = canvas.read() || {};
const kind = d.diagramKind || "";
const nodes = (d.nodes || []).filter(n => n && n.shape !== "note");
const groups = d.groups || [];
const ids = new Set(nodes.map(n => n.id));
// Only node-to-node edges carry control flow; edges to group ids or notes are ignored.
const edges = (d.edges || []).filter(e => e && ids.has(e.source) && ids.has(e.target) && e.source !== e.target);

const END_WORDS = ["结束", "完成", "闭环", "终止", "归档", "关闭", "end", "finish", "done", "complete"];
const isEndLabel = n => END_WORDS.some(w => String(n.label || "").toLowerCase().indexOf(w) >= 0);

const out = new Map();
const inc = new Map();
nodes.forEach(n => { out.set(n.id, []); inc.set(n.id, []); });
edges.forEach(e => { out.get(e.source).push(e); inc.get(e.target).push(e); });

const problems = [];
const add = (code, list, message) => problems.push({ code, ids: list, message });
const name = n => `${n.id}（${n.label || ""}）`;

const starts = nodes.filter(n => n.shape === "stadium" && inc.get(n.id).length === 0 && out.get(n.id).length > 0);
const ends = nodes.filter(n => out.get(n.id).length === 0 && inc.get(n.id).length > 0 && (n.shape === "stadium" || isEndLabel(n)));
const endIds = new Set(ends.map(n => n.id));

if (nodes.length >= 3 && starts.length === 0) add("no_start", [], "no start node: add a shape \"stadium\" (tone blue) with no incoming edge");
if (nodes.length >= 3 && ends.length === 0) add("no_end", [], "no end node: add a shape \"stadium\" (tone emerald) and connect the terminal branches to it");

nodes.forEach(n => {
  const o = out.get(n.id);
  const i = inc.get(n.id);
  if (n.shape === "diamond") {
    if (o.length < 2) add("diamond_branches", [n.id], `decision ${name(n)} has ${o.length} outgoing edge(s); it needs at least 2`);
    const unlabeled = o.filter(e => !String(e.label || "").trim()).map(e => e.id);
    if (unlabeled.length > 0) add("diamond_unlabeled", [n.id].concat(unlabeled), `decision ${name(n)} has branch edges without a condition label`);
  }
  if (o.length === 0 && i.length === 0 && nodes.length > 1) {
    add("isolated", [n.id], `${name(n)} has no edges`);
  } else if (o.length === 0 && !endIds.has(n.id)) {
    add("dead_end", [n.id], `${name(n)} has no next step and is not an end stadium`);
  }
  if (n.iconSemantic) add("flow_icon", [n.id], `${name(n)} has iconSemantic "${n.iconSemantic}"; flowchart nodes should leave it empty`);
});

const walk = (seeds, next) => {
  const seen = new Set(seeds);
  const queue = seeds.slice();
  while (queue.length > 0) {
    const id = queue.shift();
    next(id).forEach(nid => { if (!seen.has(nid)) { seen.add(nid); queue.push(nid); } });
  }
  return seen;
};

// Reachability from the start (or from every node without incoming edges when no start stadium exists).
const seeds = (starts.length > 0 ? starts : nodes.filter(n => inc.get(n.id).length === 0 && out.get(n.id).length > 0)).map(n => n.id);
if (seeds.length > 0) {
  const reached = walk(seeds, id => out.get(id).map(e => e.target));
  const unreachable = nodes.filter(n => !reached.has(n.id) && (inc.get(n.id).length > 0 || out.get(n.id).length > 0)).map(n => n.id);
  if (unreachable.length > 0) add("unreachable", unreachable, "nodes not reachable from the start");
}
if (ends.length > 0) {
  const flagged = new Set();
  problems.forEach(p => { if (p.code === "dead_end" || p.code === "isolated") p.ids.forEach(id => flagged.add(id)); });
  const reaching = walk(Array.from(endIds), id => inc.get(id).map(e => e.source));
  const stuck = nodes.filter(n => !reaching.has(n.id) && !flagged.has(n.id)).map(n => n.id);
  if (stuck.length > 0) add("no_path_to_end", stuck, "nodes that can never reach an end (closed loop without exit)");
}

if (kind === "swimlane") {
  const lanes = groups.filter(g => g.kind === "swimlane" || !g.kind);
  if (lanes.length < 2) add("swimlane_lanes", lanes.map(g => g.id), "a swimlane needs at least 2 groups with kind \"swimlane\"");
  const ungrouped = nodes.filter(n => !n.groupId).map(n => n.id);
  if (ungrouped.length > 0) add("swimlane_ungrouped", ungrouped, "swimlane nodes without a lane (groupId)");
}

return {
  ok: problems.filter(p => p.code !== "flow_icon").length === 0,
  diagramKind: kind,
  starts: starts.map(n => n.id),
  ends: ends.map(n => n.id),
  problems,
};
