// crossings.js — find the edges and nodes behind crossings / clutter and suggest removals or merges (read-only).
//
// args (optional): { max?: number }  maximum number of suggestions (default 8)
// returns: {
//   quality:     { score, passed, crossings, edgesThroughNodes, maxNodeDegree },
//   hotspots:    [{ id, type: "edge"|"node"|"group", label, hits, rules }]   ids most often named by issues
//   suggestions: [{ action, ids, reason }]
// }
// actions: fold_into_note (ids = nodes; run architecture-diagram/scripts/fold-cross-cutting.js with args.ids),
//          merge_edges (keep ids[0] with bidirectional: true, remove the rest), edge_to_group (replace ids with one
//          edge from the hub to the group), remove_edge (secondary edge named by issues), fix_layerHint (edge spans
//          more than 2 tiers), trim_hub (hub with no shared group; consider dropping its weakest edges).

const opts = args || {};
const max = typeof opts.max === "number" && opts.max > 0 ? Math.floor(opts.max) : 8;

const report = canvas.check() || {};
const q = report.quality || {};
const d = canvas.read() || {};
const nodes = d.nodes || [];
const edges = d.edges || [];
const groups = d.groups || [];

const nodeById = new Map();
const groupById = new Map();
const edgeById = new Map();
nodes.forEach(n => nodeById.set(n.id, n));
groups.forEach(g => groupById.set(g.id, g));
edges.forEach(e => edgeById.set(e.id, e));

const nameOf = id => {
  const x = nodeById.get(id) || groupById.get(id);
  return x && x.label ? x.label : id;
};
const edgeText = e => nameOf(e.source) + "→" + nameOf(e.target) + (e.label ? "·" + e.label : "");
const typeOf = id => (edgeById.has(id) ? "edge" : nodeById.has(id) ? "node" : groupById.has(id) ? "group" : "unknown");

// 1. How often each id is named by an issue, and by which rules.
const hits = new Map();
(q.issues || []).forEach(iss => {
  (iss.affectedIds || []).forEach(id => {
    const h = hits.get(id) || { hits: 0, rules: [] };
    h.hits++;
    if (iss.ruleId && h.rules.indexOf(iss.ruleId) < 0) h.rules.push(iss.ruleId);
    hits.set(id, h);
  });
});
const hitCount = id => (hits.has(id) ? hits.get(id).hits : 0);
const hotspots = Array.from(hits.keys())
  .map(id => {
    const t = typeOf(id);
    return { id, type: t, label: t === "edge" ? edgeText(edgeById.get(id)) : nameOf(id), hits: hits.get(id).hits, rules: hits.get(id).rules };
  })
  .sort((a, b) => b.hits - a.hits)
  .slice(0, 12);

// 2. Degree and incident edges per node.
const incident = new Map();
edges.forEach(e => {
  if (e.source === e.target) return;
  [e.source, e.target].forEach(id => {
    if (!incident.has(id)) incident.set(id, []);
    incident.get(id).push(e);
  });
});
const degree = id => (incident.has(id) ? incident.get(id).length : 0);

const suggestions = [];
const covered = new Set(); // edge ids already part of a suggestion
const suggest = (action, ids, reason) => {
  suggestions.push({ action, ids, reason });
  if (action !== "fold_into_note") ids.forEach(id => { if (edgeById.has(id)) covered.add(id); });
};

// 3. Cross-cutting nodes that are wired in.
const CROSS = ["监控", "日志", "链路", "追踪", "告警", "可观测", "配置中心", "注册中心", "审计", "prometheus", "grafana",
  "elk", "loki", "jaeger", "skywalking", "zipkin", "otel", "opentelemetry", "nacos", "apollo", "consul", "monitor",
  "logging", "tracing", "alert", "audit"];
const isCross = n => {
  if (String(n.iconSemantic || "").indexOf("obs.") === 0) return true;
  const s = [n.label, n.subLabel].filter(Boolean).join(" ").toLowerCase();
  return CROSS.some(w => (/^[a-z]/.test(w) ? new RegExp("(^|[^a-z])" + w).test(s) : s.indexOf(w) >= 0));
};
const wiredCross = nodes.filter(n => n.shape !== "note" && degree(n.id) > 0 && isCross(n));
if (wiredCross.length > 0 && wiredCross.length * 2 <= nodes.length) {
  const edgeCount = wiredCross.reduce((s, n) => s + degree(n.id), 0);
  suggest("fold_into_note", wiredCross.map(n => n.id),
    `cross-cutting nodes wired with ${edgeCount} edge(s): ${wiredCross.map(n => n.label || n.id).join("、")}; fold them into one note node without edges`);
  wiredCross.forEach(n => incident.get(n.id).forEach(e => covered.add(e.id)));
}

// 4. Several edges between the same pair.
const pairs = new Map();
edges.forEach(e => {
  if (e.source === e.target) return;
  const k = e.source < e.target ? e.source + "|" + e.target : e.target + "|" + e.source;
  if (!pairs.has(k)) pairs.set(k, []);
  pairs.get(k).push(e);
});
pairs.forEach(list => {
  if (list.length > 1 && !list.every(e => covered.has(e.id))) {
    suggest("merge_edges", list.map(e => e.id),
      `${list.length} edges between ${nameOf(list[0].source)} and ${nameOf(list[0].target)}; keep one with bidirectional: true`);
  }
});

// 5. Hubs (degree > 5): edges to several members of one group collapse into one edge to that group.
nodes.filter(n => degree(n.id) > 5).sort((a, b) => degree(b.id) - degree(a.id)).forEach(hub => {
  const byGroup = new Map();
  incident.get(hub.id).forEach(e => {
    const other = nodeById.get(e.source === hub.id ? e.target : e.source);
    if (!other || !other.groupId || other.groupId === hub.groupId) return;
    if (!byGroup.has(other.groupId)) byGroup.set(other.groupId, []);
    byGroup.get(other.groupId).push(e);
  });
  let merged = false;
  byGroup.forEach((list, gid) => {
    const open = list.filter(e => !covered.has(e.id));
    if (open.length >= 2) {
      merged = true;
      suggest("edge_to_group", open.map(e => e.id),
        `hub ${hub.label || hub.id} (degree ${degree(hub.id)}) has ${open.length} edges into group ${nameOf(gid)}; replace them with one edge to group id "${gid}"`);
    }
  });
  if (!merged) {
    const weakest = incident.get(hub.id).filter(e => !covered.has(e.id))
      .sort((a, b) => hitCount(b.id) - hitCount(a.id)).slice(0, degree(hub.id) - 5).map(e => e.id);
    if (weakest.length > 0) {
      suggest("trim_hub", weakest,
        `hub ${hub.label || hub.id} has degree ${degree(hub.id)}; these edges are the most implicated in issues — drop the secondary ones`);
    }
  }
});

// 6. Edges named by issues, most implicated first.
edges.filter(e => hitCount(e.id) > 0 && !covered.has(e.id))
  .sort((a, b) => hitCount(b.id) - hitCount(a.id))
  .forEach(e => {
    suggest("remove_edge", [e.id], `${edgeText(e)} is named by ${hits.get(e.id).rules.join(", ")} (${hitCount(e.id)}×); remove it if it is not on the main path`);
  });

// 7. Edges spanning more than 2 layerHint tiers (only when tiers are actually used).
const tiers = new Set(nodes.map(n => (typeof n.layerHint === "number" ? n.layerHint : 0)));
if (tiers.size > 1) {
  edges.forEach(e => {
    const a = nodeById.get(e.source);
    const b = nodeById.get(e.target);
    if (!a || !b || covered.has(e.id)) return;
    const span = Math.abs((a.layerHint || 0) - (b.layerHint || 0));
    if (span > 2) {
      suggest("fix_layerHint", [e.id], `${edgeText(e)} spans ${span} tiers (layerHint ${a.layerHint || 0}→${b.layerHint || 0}); move an endpoint to an adjacent tier or drop the edge`);
    }
  });
}

return {
  quality: {
    score: q.score,
    passed: q.passed,
    crossings: q.crossings,
    edgesThroughNodes: q.edgesThroughNodes,
    maxNodeDegree: q.maxNodeDegree,
  },
  hotspots,
  suggestions: suggestions.slice(0, max),
};
