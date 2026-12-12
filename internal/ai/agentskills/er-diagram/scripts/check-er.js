// check-er.js — consistency check of the ER model on the canvas (read-only).
//
// args: none.
// returns: { ok, entities: n, relationships: n, problems: [{code, ids, message, suggestion?}] }
// codes: no_fields, missing_pk, duplicate_field, fk_without_edge, fk_unresolved, non_er_edge_kind, isolated_entity
// fk_without_edge carries suggestion {source, target, kind} for the missing relationship edge.

const d = canvas.read() || {};
const entities = (d.nodes || []).filter(n => n && n.shape === "er_entity");
const entityIds = new Set(entities.map(n => n.id));
const edges = (d.edges || []).filter(e => e && entityIds.has(e.source) && entityIds.has(e.target));
const isER = e => String(e.kind || "").indexOf("er_") === 0;

const problems = [];
const add = (code, ids, message, suggestion) => {
  const p = { code, ids, message };
  if (suggestion) p.suggestion = suggestion;
  problems.push(p);
};
const name = n => `${n.id}（${n.label || ""}）`;

// Linked pairs (direction-free) and per-entity relationship count.
const pairKey = (a, b) => (a < b ? a + "|" + b : b + "|" + a);
const linked = new Set();
const relCount = new Map();
edges.forEach(e => {
  linked.add(pairKey(e.source, e.target));
  relCount.set(e.source, (relCount.get(e.source) || 0) + 1);
  relCount.set(e.target, (relCount.get(e.target) || 0) + 1);
  if (!isER(e)) add("non_er_edge_kind", [e.id], `edge ${e.id} between tables has kind "${e.kind || ""}"; use er_1_n, er_1_1 or er_n_m`);
});

// Resolve "user_id" / "userId" / "order_no" to a table by name: users, usr_user, t_user, user_accounts ...
const norm = s => String(s || "").toLowerCase().replace(/[^a-z0-9_]/g, "");
const fkBase = f => norm(String(f.name || "").replace(/([a-z])([A-Z])/g, "$1_$2")).replace(/_(id|no|code|key|uuid)$/, "");
const tableNames = n => [norm(n.label), norm(n.id)].filter(Boolean);
const resolveRef = (base, self) => {
  if (!base) return null;
  const forms = [base, base + "s", base + "es", base.replace(/y$/, "ies")];
  const score = n => {
    let best = 0;
    tableNames(n).forEach(t => {
      forms.forEach(f => {
        if (t === f) best = Math.max(best, 3);
        else if (t.endsWith("_" + f)) best = Math.max(best, 2);
        else if (t.indexOf(f + "_") === 0) best = Math.max(best, 1);
      });
    });
    return best;
  };
  let best = null;
  let bestScore = 0;
  entities.forEach(n => {
    if (n.id === self.id) return;
    const s = score(n);
    if (s > bestScore) { best = n; bestScore = s; }
  });
  return best;
};

entities.forEach(n => {
  const fields = Array.isArray(n.erFields) ? n.erFields : [];
  if (fields.length === 0) {
    add("no_fields", [n.id], `table ${name(n)} has no erFields`);
    return;
  }
  if (!fields.some(f => f && f.pk)) add("missing_pk", [n.id], `table ${name(n)} has no primary key (pk: true)`);
  const seen = new Set();
  fields.forEach(f => {
    const k = norm(f && f.name);
    if (!k) return;
    if (seen.has(k)) add("duplicate_field", [n.id], `table ${name(n)} lists field "${f.name}" twice`);
    seen.add(k);
  });
  fields.filter(f => f && f.fk).forEach(f => {
    const ref = resolveRef(fkBase(f), n);
    if (ref) {
      if (!linked.has(pairKey(ref.id, n.id))) {
        add("fk_without_edge", [n.id, ref.id], `${name(n)}.${f.name} references ${name(ref)} but no relationship edge connects them`,
          { source: ref.id, target: n.id, kind: "er_1_n" });
      }
    } else if (!relCount.get(n.id)) {
      add("fk_unresolved", [n.id], `${name(n)}.${f.name} is a foreign key but the table has no relationship edge and the referenced table could not be guessed`);
    }
  });
});

if (entities.length > 1) {
  entities.forEach(n => {
    if (!relCount.get(n.id)) add("isolated_entity", [n.id], `table ${name(n)} has no relationship edge`);
  });
}

return { ok: problems.length === 0, entities: entities.length, relationships: edges.length, problems };
