// fold-cross-cutting.js — fold cross-cutting nodes (monitoring, logging, tracing, alerting, config / registry
// centers, audit) into ONE note node without edges.
//
// args (all optional):
//   ids     string[]  nodes to fold; when omitted they are detected from label / subLabel / iconSemantic keywords
//   noteId  string    id of the note node to create or extend (default: an existing matching note, else "note_ops")
//   label   string    note label (default chosen from what is folded: "可观测性" / "可观测性与治理" / "平台治理")
//   dryRun  boolean   only report what would be folded
//
// returns: { folded: [{id, label}], missing: [ids], removedEdges: [ids], removedGroups: [ids],
//            note: {id, label, subLabel}, quality } or { folded: [], reason } when nothing was done.

const opts = args || {};
const d = canvas.read() || {};
const nodes = d.nodes || [];
const edges = d.edges || [];
const groups = d.groups || [];

const OBS = ["监控", "日志", "链路", "追踪", "告警", "可观测", "prometheus", "grafana", "elk", "loki", "jaeger",
  "skywalking", "zipkin", "otel", "opentelemetry", "sentry", "zabbix", "monitor", "logging", "tracing", "alert"];
const GOV = ["配置中心", "注册中心", "审计", "nacos", "apollo", "consul", "eureka", "zookeeper", "service registry",
  "config center", "audit"];

const text = n => [n.label, n.subLabel, n.iconSemantic].filter(Boolean).join(" ").toLowerCase();
// ASCII keywords must start a word ("otel" must not match "hotel"); Chinese keywords match anywhere.
const matchesAny = (s, words) => words.some(w => /^[a-z]/.test(w)
  ? new RegExp("(^|[^a-z])" + w).test(s)
  : s.indexOf(w) >= 0);
const isObs = n => String(n.iconSemantic || "").indexOf("obs.") === 0 || matchesAny(text(n), OBS);
const isGov = n => matchesAny(text(n), GOV);

const nodeById = new Map();
nodes.forEach(n => nodeById.set(n.id, n));

// The note to create or extend.
let note = opts.noteId ? nodeById.get(opts.noteId) : null;
if (!note) {
  note = nodes.find(n => n.shape === "note" && (isObs(n) || isGov(n) || /横切|治理|运维/.test(n.label || ""))) || null;
}
const noteId = opts.noteId || (note ? note.id : "note_ops");

// Nodes to fold.
let missing = [];
let targets;
if (Array.isArray(opts.ids) && opts.ids.length > 0) {
  targets = opts.ids.map(id => nodeById.get(id)).filter(Boolean);
  missing = opts.ids.filter(id => !nodeById.has(id));
} else {
  targets = nodes.filter(n => n.shape !== "note" && n.id !== noteId && (isObs(n) || isGov(n)));
  const real = nodes.filter(n => n.shape !== "note").length;
  if (targets.length > 0 && targets.length * 2 > real) {
    return { folded: [], reason: "most nodes match cross-cutting keywords; this diagram seems to be about them. Pass args.ids explicitly if folding is really wanted.", candidates: targets.map(n => n.id) };
  }
}
targets = targets.filter(n => n.id !== noteId && n.shape !== "note");
if (targets.length === 0) {
  return { folded: [], missing, reason: "no cross-cutting nodes found" };
}

const foldIds = new Set(targets.map(n => n.id));
const removedEdges = edges.filter(e => foldIds.has(e.source) || foldIds.has(e.target)).map(e => e.id);

// Groups left without any node or child group are removed too.
const remainingGroupUse = new Set();
nodes.forEach(n => { if (!foldIds.has(n.id) && n.groupId) remainingGroupUse.add(n.groupId); });
groups.forEach(g => { if (g.parentGroupId) remainingGroupUse.add(g.parentGroupId); });
const removedGroups = groups
  .filter(g => !remainingGroupUse.has(g.id) && targets.some(n => n.groupId === g.id))
  .map(g => g.id);

// Note text: existing items first, then the folded labels; keep it short.
const items = [];
const addItem = s => {
  const v = String(s || "").trim();
  if (v && items.indexOf(v) < 0) items.push(v);
};
if (note && note.subLabel) note.subLabel.split(/\s*[\/、,，|]\s*/).forEach(addItem);
targets.forEach(n => addItem(n.label));
let subLabel = items.join(" / ");
if (subLabel.length > 60) {
  let kept = [];
  for (const it of items) {
    if ((kept.concat([it]).join(" / ") + " 等").length > 60) break;
    kept.push(it);
  }
  subLabel = kept.join(" / ") + " 等";
}

const anyObs = targets.some(isObs) || (note && isObs(note));
const anyGov = targets.some(n => !isObs(n));
const label = opts.label || (note && note.label) || (anyObs && anyGov ? "可观测性与治理" : anyObs ? "可观测性" : "平台治理");

const result = {
  folded: targets.map(n => ({ id: n.id, label: n.label })),
  missing,
  removedEdges,
  removedGroups,
  note: { id: noteId, label, subLabel },
};
if (opts.dryRun) return result;

canvas.remove({ ids: Array.from(foldIds).concat(removedGroups) });
const rep = canvas.draw({
  stepLabel: "收拢横切能力",
  nodes: [{ id: noteId, label, subLabel, shape: "note", tone: "slate", iconSemantic: "" }],
});
result.quality = rep && rep.quality;
return result;
