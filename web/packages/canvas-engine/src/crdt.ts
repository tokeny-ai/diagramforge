// DiagramForge Headless Canvas Engine — Isomorphic Field-Level LWW-Element-Map CRDT,
// 5-Digit Colon HLC, Paste Auto-Chunking (<=100 mutations & <=180KB), Sanitize-on-Rebase,
// and Per-User Inverse Undo Stack (MAX_UNDO_DEPTH=100).
// Aligned with D04 v1.1.0, D07 v1.1.0 & internal/graph/scene.go.
// Strictly zero React / ReactDOM / Tailwind / Zustand imports.

import { decompress as fzstdDecompress } from 'fzstd';
import {
  ElementLabel,
  ElementStyle,
  ElementType,
  FieldUndoDelta,
  Mutation,
  OpAckPayload,
  OpBatchPayload,
  OpKind,
  PendingOpRecord,
  RemoteOpBatch,
  RenderStyle,
  SceneDocument,
  SceneElement,
  UndoExecutionResult,
  UndoTransaction,
  WSFrame,
  crc32,
  fnv1a32,
  isContainerType,
  q2,
  sha256Hex,
  utf8ByteLength,
} from './types.ts';

// ── Constants ────────────────────────────────────────────────────────────────

export const MAX_CLOCK_DRIFT_MS = 5_000;
export const MAX_LOGICAL_COUNT = 65_535;
export const MAX_UNDO_DEPTH = 100;
export const MAX_CHUNK_MUTATIONS = 100;
export const MAX_CHUNK_FRAME_BYTES = 180 * 1024; // 180 KB safety margin under 256 KB WS SetReadLimit
export const MAX_SNAPSHOT_RAW_BYTES = 32 * 1024 * 1024; // 32 MB decompression guard

export const SNAPSHOT_FRAME_HEADER_LEN = 28;
export const SNAPSHOT_FRAME_VERSION = 0x01;
export const SNAPSHOT_FLAG_ZSTD_COMPRESSED = 1 << 0; // 0x01
export const SNAPSHOT_FLAG_HAS_TAIL_DELTA = 1 << 1; // 0x02
export const SNAPSHOT_FLAG_ROLLBACK_RESET = 1 << 2; // 0x04

const HLC_REGEX = /^[0-9]{13,16}:[0-9]{5}:[0-9a-zA-Z_-]{4,32}$/;

// ── 5-Digit Colon HLC (<ms13..16>:<lc5>:<nodeId>) ────────────────────────────

export interface HLC {
  pt: number;
  lc: number;
  nodeId: string;
}

export function isValidHLC(s: string): boolean {
  return HLC_REGEX.test(s);
}

export function formatHLC(h: HLC): string {
  const ptStr = String(Math.max(0, Math.floor(h.pt))).padStart(13, '0');
  const lcStr = String(Math.max(0, Math.min(MAX_LOGICAL_COUNT, Math.floor(h.lc)))).padStart(5, '0');
  return `${ptStr}:${lcStr}:${h.nodeId}`;
}

export function parseHLC(s: string): HLC {
  if (!s) return { pt: 0, lc: 0, nodeId: '' };
  const idx1 = s.indexOf(':');
  const idx2 = idx1 >= 0 ? s.indexOf(':', idx1 + 1) : -1;
  if (idx1 < 0 || idx2 < 0) {
    throw new Error(`DFG_COL_INVALID_OP: invalid HLC format "${s}"`);
  }
  const pt = Number.parseInt(s.slice(0, idx1), 10);
  const lcStr = s.slice(idx1 + 1, idx2);
  const nodeId = s.slice(idx2 + 1);
  if (lcStr.length !== 5 || !Number.isFinite(pt) || pt < 0 || nodeId.length < 4 || nodeId.length > 32) {
    throw new Error(`DFG_COL_INVALID_OP: invalid HLC format "${s}"`);
  }
  const lc = Number.parseInt(lcStr, 10);
  if (!Number.isFinite(lc) || lc < 0 || lc > MAX_LOGICAL_COUNT) {
    throw new Error(`DFG_COL_INVALID_OP: invalid HLC counter "${s}"`);
  }
  return { pt, lc, nodeId };
}

export function compareHLC(a: HLC, b: HLC): number {
  if (a.pt !== b.pt) return a.pt < b.pt ? -1 : 1;
  if (a.lc !== b.lc) return a.lc < b.lc ? -1 : 1;
  if (a.nodeId < b.nodeId) return -1;
  if (a.nodeId > b.nodeId) return 1;
  return 0;
}

export function compareHLCStrings(a: string, b: string): number {
  if (a === b) return 0;
  if (!a) return -1;
  if (!b) return 1;
  return compareHLC(parseHLC(a), parseHLC(b));
}

export class ClientHLC {
  private pt: number;
  private lc: number;
  public nodeId: string;

  constructor(nodeId: string, initialPt = 0, initialLc = 0) {
    this.nodeId = nodeId;
    this.pt = initialPt;
    this.lc = initialLc;
  }

  public setNodeId(nodeId: string): void {
    const trimmed = nodeId.trim();
    if (trimmed) {
      this.nodeId = trimmed;
    }
  }

  public current(): HLC {
    return { pt: this.pt, lc: this.lc, nodeId: this.nodeId };
  }

  public currentString(): string {
    return formatHLC(this.current());
  }

  public tick(nowMs = Date.now()): string {
    const nextPt = Math.max(this.pt, Math.floor(nowMs));
    if (nextPt === this.pt) {
      if (this.lc >= MAX_LOGICAL_COUNT) {
        this.pt = nextPt + 1;
        this.lc = 0;
      } else {
        this.lc++;
      }
    } else {
      this.pt = nextPt;
      this.lc = 0;
    }
    return this.currentString();
  }

  public receive(remoteHlcStr: string, nowMs = Date.now()): string {
    if (!remoteHlcStr) return this.currentString();
    const remote = parseHLC(remoteHlcStr);
    const nextPt = Math.max(this.pt, remote.pt, Math.floor(nowMs));
    let nextLc = 0;
    if (nextPt === this.pt && nextPt === remote.pt) {
      nextLc = Math.max(this.lc, remote.lc) + 1;
    } else if (nextPt === this.pt) {
      nextLc = this.lc + 1;
    } else if (nextPt === remote.pt) {
      nextLc = remote.lc + 1;
    } else {
      nextLc = 0;
    }
    if (nextLc > MAX_LOGICAL_COUNT) {
      this.pt = nextPt + 1;
      this.lc = 0;
    } else {
      this.pt = nextPt;
      this.lc = nextLc;
    }
    return this.currentString();
  }
}

// ── Fractional Indexing (Isomorphic with Go graph.FractionalBetween) ─────────

const BASE62_DIGITS = '0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz';

/**
 * Generates a Base62 key strictly between a and b (a < mid < b).
 * Strictly isomorphic with Go internal/graph/scene.go FractionalBetween:
 * - Never emits a key ending with '0' (so a strict midpoint always exists between any two valid keys).
 */
export function fractionalBetween(a: string, b: string): string {
  if (!a && !b) return 'a1';
  if (!a) {
    let out = '';
    for (let i = 0; i < b.length; i++) {
      let bi = BASE62_DIGITS.indexOf(b[i]);
      if (bi < 0) bi = 0;
      if (bi > 1) {
        out += BASE62_DIGITS[Math.floor(bi / 2)];
        return out;
      }
      if (bi === 1) {
        out += '0V';
        return out;
      }
      out += '0';
    }
    return '0';
  }
  if (!b) {
    const idx = BASE62_DIGITS.indexOf(a[0]);
    if (idx >= 0 && idx < BASE62_DIGITS.length - 2) {
      return BASE62_DIGITS[Math.floor((idx + BASE62_DIGITS.length) / 2)];
    }
    return a + 'V';
  }
  if (a >= b) {
    return a + 'V';
  }
  const maxLen = Math.max(a.length, b.length);
  let out = '';
  for (let i = 0; i <= maxLen; i++) {
    let ai = 0;
    if (i < a.length) {
      ai = BASE62_DIGITS.indexOf(a[i]);
      if (ai < 0) ai = 0;
    }
    let bi = BASE62_DIGITS.length;
    if (i < b.length) {
      bi = BASE62_DIGITS.indexOf(b[i]);
      if (bi < 0) bi = BASE62_DIGITS.length;
    }
    if (i >= a.length && i < b.length && bi === 0) {
      out += '0';
      continue;
    }
    if (ai === bi) {
      out += BASE62_DIGITS[ai];
      continue;
    }
    if (bi - ai > 1) {
      const mid = Math.floor((ai + bi) / 2);
      out += BASE62_DIGITS[mid];
      return out;
    }
    // Adjacent digits (bi === ai + 1): emit ai and step strictly above a's suffix
    out += BASE62_DIGITS[ai];
    for (let j = i + 1; j < a.length; j++) {
      let aj = BASE62_DIGITS.indexOf(a[j]);
      if (aj < 0) aj = 0;
      if (aj < BASE62_DIGITS.length - 1) {
        out += BASE62_DIGITS[Math.floor((aj + BASE62_DIGITS.length) / 2)];
        return out;
      }
      out += BASE62_DIGITS[aj];
    }
    out += 'V';
    return out;
  }
  return a + 'V';
}

// ── Field-Level LWW-Element-Map CRDT State ───────────────────────────────────

export interface FieldRegister {
  value: unknown;
  hlc: string;
  actorId?: string;
}

export interface ElementRegisters {
  id: string;
  type: ElementType;
  createdHLC: string;
  createdBy?: string;
  deleted: FieldRegister;
  zIndex: FieldRegister;
  fields: Map<string, FieldRegister>;
}

export interface SerializedElementRegisters {
  id: string;
  type: ElementType;
  createdHLC?: string;
  createdBy?: string;
  deleted: { v: boolean; h: string; a?: string };
  zIndex?: { v: string; h: string; a?: string };
  fields: Record<string, { v: unknown; h: string; a?: string }>;
}

export interface SerializedLWWDocumentState {
  schemaVersion?: number;
  docId: string;
  title?: string;
  renderStyle?: RenderStyle;
  theme?: 'light' | 'dark';
  baseSeq?: number;
  seq?: number;
  zEpoch?: number;
  roomHlc?: string;
  roomHLC?: string;
  minCompactSeq?: number;
  reason?: string;
  elements: Record<string, SerializedElementRegisters>;
}

function deepCloneValue<T>(v: T): T {
  if (v === null || typeof v !== 'object') return v;
  if (typeof structuredClone === 'function') return structuredClone(v);
  return JSON.parse(JSON.stringify(v)) as T;
}

export class LWWDocumentState {
  public docId: string;
  public title: string;
  public renderStyle: RenderStyle;
  public theme: 'light' | 'dark';
  public seq: number;
  public zEpoch: number;
  public roomHLC: string;
  public readonly elements = new Map<string, ElementRegisters>();

  constructor(docId: string, title = 'Untitled') {
    this.docId = docId;
    this.title = title;
    this.renderStyle = 'formal';
    this.theme = 'light';
    this.seq = 0;
    this.zEpoch = 1;
    this.roomHLC = '';
  }

  public static fromSerialized(raw: SerializedLWWDocumentState): LWWDocumentState {
    const state = new LWWDocumentState(raw.docId, raw.title ?? 'Untitled');
    state.renderStyle = raw.renderStyle ?? 'formal';
    state.theme = raw.theme ?? 'light';
    state.seq = raw.baseSeq ?? raw.seq ?? 0;
    state.zEpoch = raw.zEpoch ?? 1;
    state.roomHLC = raw.roomHLC ?? raw.roomHlc ?? '';

    for (const [id, er] of Object.entries(raw.elements || {})) {
      const fields = new Map<string, FieldRegister>();
      for (const [fk, reg] of Object.entries(er.fields || {})) {
        fields.set(fk, { value: deepCloneValue(reg.v), hlc: reg.h, actorId: reg.a });
      }
      const zReg = er.zIndex
        ? { value: er.zIndex.v, hlc: er.zIndex.h, actorId: er.zIndex.a }
        : fields.get('zIndex') ?? { value: 'a0', hlc: '' };
      state.elements.set(id, {
        id,
        type: er.type,
        createdHLC: er.createdHLC ?? er.deleted?.h ?? '',
        createdBy: er.createdBy,
        deleted: {
          value: Boolean(er.deleted?.v),
          hlc: er.deleted?.h ?? '',
          actorId: er.deleted?.a,
        },
        zIndex: zReg,
        fields,
      });
    }
    return state;
  }

  public toSerialized(): SerializedLWWDocumentState {
    const elements: Record<string, SerializedElementRegisters> = {};
    const ids = Array.from(this.elements.keys()).sort();
    for (const id of ids) {
      const er = this.elements.get(id)!;
      const fields: Record<string, { v: unknown; h: string; a?: string }> = {};
      const fkeys = Array.from(er.fields.keys()).sort();
      for (const fk of fkeys) {
        const reg = er.fields.get(fk)!;
        fields[fk] = reg.actorId ? { v: reg.value, h: reg.hlc, a: reg.actorId } : { v: reg.value, h: reg.hlc };
      }
      elements[id] = {
        id: er.id,
        type: er.type,
        createdHLC: er.createdHLC,
        createdBy: er.createdBy,
        deleted: { v: Boolean(er.deleted.value), h: er.deleted.hlc, a: er.deleted.actorId },
        zIndex: { v: String(er.zIndex.value ?? 'a0'), h: er.zIndex.hlc, a: er.zIndex.actorId },
        fields,
      };
    }
    return {
      docId: this.docId,
      title: this.title,
      renderStyle: this.renderStyle,
      theme: this.theme,
      seq: this.seq,
      zEpoch: this.zEpoch,
      roomHlc: this.roomHLC,
      elements,
    };
  }

  public getFieldRegister(elementId: string, fieldPath: string): FieldRegister | undefined {
    const er = this.elements.get(elementId);
    if (!er) return undefined;
    if (fieldPath === '__deleted__') return er.deleted;
    if (fieldPath === '__zIndex__' || fieldPath === 'zIndex') return er.zIndex;
    return er.fields.get(fieldPath);
  }

  public isActiveContainer(elementId: string): boolean {
    if (!elementId) return false;
    const er = this.elements.get(elementId);
    if (!er) return false;
    if (er.deleted.value === true) return false;
    return isContainerType(er.type);
  }

  public applySetField(
    elementId: string,
    elementType: ElementType | undefined,
    fieldPath: string,
    value: unknown,
    hlc: string,
    actorId?: string,
  ): boolean {
    let er = this.elements.get(elementId);
    if (!er) {
      er = {
        id: elementId,
        type: elementType ?? 'shape',
        createdHLC: hlc,
        createdBy: actorId,
        deleted: { value: false, hlc: '' },
        zIndex: { value: 'a0', hlc: '' },
        fields: new Map(),
      };
      this.elements.set(elementId, er);
    } else if (elementType && !er.type) {
      er.type = elementType;
    }

    if (fieldPath === '__deleted__') {
      if (compareHLCStrings(hlc, er.deleted.hlc) > 0) {
        er.deleted = { value: Boolean(value), hlc, actorId };
        return true;
      }
      return false;
    }

    if (fieldPath === '__zIndex__' || fieldPath === 'zIndex') {
      if (compareHLCStrings(hlc, er.zIndex.hlc) > 0) {
        er.zIndex = { value: String(value), hlc, actorId };
        er.fields.set('zIndex', er.zIndex);
        return true;
      }
      return false;
    }

    const cur = er.fields.get(fieldPath);
    if (!cur || compareHLCStrings(hlc, cur.hlc) > 0) {
      er.fields.set(fieldPath, { value: deepCloneValue(value), hlc, actorId });
      return true;
    }
    return false;
  }

  public applyMutationLWW(
    mut: Mutation,
    hlc: string,
    actorId?: string,
  ): { effectiveFieldCount: number } {
    let effective = 0;

    if (mut.kind === 'delete_element') {
      if (this.applySetField(mut.elementId, mut.elementType, '__deleted__', true, hlc, actorId)) {
        effective++;
      }
      return { effectiveFieldCount: effective };
    }

    if (mut.kind === 'revive_element') {
      if (this.applySetField(mut.elementId, mut.elementType, '__deleted__', false, hlc, actorId)) {
        effective++;
      }
      if (mut.fields) {
        for (const [fk, fv] of Object.entries(mut.fields)) {
          if (this.applySetField(mut.elementId, mut.elementType, fk, fv, hlc, actorId)) {
            effective++;
          }
        }
      }
      return { effectiveFieldCount: effective };
    }

    if (mut.kind === 'upsert_element') {
      if (this.applySetField(mut.elementId, mut.elementType, '__deleted__', false, hlc, actorId)) {
        effective++;
      }
      if (mut.fields) {
        for (const [fk, fv] of Object.entries(mut.fields)) {
          if (this.applySetField(mut.elementId, mut.elementType, fk, fv, hlc, actorId)) {
            effective++;
          }
        }
      }
      return { effectiveFieldCount: effective };
    }

    // set_fields
    if (mut.fields) {
      for (const [fk, fv] of Object.entries(mut.fields)) {
        if (this.applySetField(mut.elementId, mut.elementType, fk, fv, hlc, actorId)) {
          effective++;
        }
      }
    }
    return { effectiveFieldCount: effective };
  }

  public applyMutations(mutations: readonly Mutation[], hlc: string, actorId?: string): number {
    let total = 0;
    for (let i = 0; i < mutations.length; i++) {
      total += this.applyMutationLWW(mutations[i], hlc, actorId).effectiveFieldCount;
    }
    return total;
  }

  /**
   * Deterministic 4-pass SceneDocument projection matching Go internal/graph/scene.go:
   * Pass 1: orphan parentId -> "" & laneId -> ""
   * Pass 2: cycle breaking on parentId forest by min (parentHLC, id)
   * Pass 3: enforce max container nesting depth <= 8
   * Pass 4: dangling edge endpoint detachment
   */
  public projectSceneDocument(): SceneDocument {
    const active = new Map<string, SceneElement>();
    const parentHLC = new Map<string, string>();

    for (const [id, er] of this.elements.entries()) {
      if (er.deleted.value === true) continue;
      const el: SceneElement = {
        id,
        type: er.type,
        parentId: '',
        laneId: '',
        x: 0,
        y: 0,
        width: 160,
        height: 80,
        angle: 0,
        zIndex: String(er.zIndex.value || 'a0'),
        opacity: 1.0,
        locked: false,
        collapsed: false,
        roughSeed: fnv1a32(id),
        style: {},
        label: null,
        computedTextLayout: null,
        props: {},
        metadata: {},
        isDeleted: false,
      };
      for (const [fk, reg] of er.fields.entries()) {
        applyProjectedField(el, fk, reg.value);
        if (fk === 'parentId') {
          parentHLC.set(id, reg.hlc);
        }
      }
      if (!el.zIndex) el.zIndex = 'a0';
      active.set(id, el);
    }

    // Pass 1: orphan parent elevation -> ""
    for (const el of active.values()) {
      if (el.parentId) {
        const p = active.get(el.parentId);
        if (!p || !isContainerType(p.type) || el.parentId === el.id) {
          el.parentId = '';
          el.laneId = '';
        }
      }
    }

    // Pass 2: deterministic cycle breaking on parentId forest
    const ids = Array.from(active.keys()).sort();
    const visit = new Map<string, number>(); // 0=unvisited, 1=visiting, 2=done
    for (const startId of ids) {
      if ((visit.get(startId) ?? 0) !== 0) continue;
      const path: string[] = [];
      const pos = new Map<string, number>();
      let cur = startId;
      while (cur && (visit.get(cur) ?? 0) === 0) {
        pos.set(cur, path.length);
        path.push(cur);
        visit.set(cur, 1);
        cur = active.get(cur)?.parentId ?? '';
      }
      if (cur && visit.get(cur) === 1) {
        const cycle = path.slice(pos.get(cur)!);
        let victim = cycle[0];
        for (let i = 1; i < cycle.length; i++) {
          const cid = cycle[i];
          const cmp = compareHLCStrings(parentHLC.get(cid) ?? '', parentHLC.get(victim) ?? '');
          if (cmp < 0 || (cmp === 0 && cid < victim)) {
            victim = cid;
          }
        }
        const victimEl = active.get(victim)!;
        victimEl.parentId = '';
        victimEl.laneId = '';
      }
      for (const pid of path) {
        visit.set(pid, 2);
      }
    }

    // Pass 3: enforce max container nesting depth <= 8
    for (const id of ids) {
      const el = active.get(id)!;
      let depth = 0;
      let cur = el.parentId;
      while (cur && depth < 16) {
        depth++;
        cur = active.get(cur)?.parentId ?? '';
      }
      if (depth > 8) {
        el.parentId = '';
        el.laneId = '';
      }
    }

    // Pass 4: dangling edge endpoint detachment
    for (const el of active.values()) {
      if (el.type !== 'edge') continue;
      const srcId = typeof el.props['sourceId'] === 'string' ? (el.props['sourceId'] as string) : '';
      if (srcId && (!active.has(srcId) || active.get(srcId)!.type === 'edge')) {
        el.props['sourceId'] = '';
        el.props['sourceDetached'] = true;
      }
      const dstId = typeof el.props['targetId'] === 'string' ? (el.props['targetId'] as string) : '';
      if (dstId && (!active.has(dstId) || active.get(dstId)!.type === 'edge')) {
        el.props['targetId'] = '';
        el.props['targetDetached'] = true;
      }
    }

    const elementsObj: Record<string, SceneElement> = {};
    for (const id of ids) {
      elementsObj[id] = active.get(id)!;
    }

    return {
      schemaVersion: 1,
      docId: this.docId,
      title: this.title,
      renderStyle: this.renderStyle,
      theme: this.theme,
      zEpoch: this.zEpoch,
      seq: this.seq,
      elements: elementsObj,
    };
  }

  /**
   * Deterministic SHA-256 digest matching Go internal/graph/scene.go StateHash().
   */
  public stateHash(): string {
    const doc = this.projectSceneDocument();
    const ids = Object.keys(doc.elements).sort();
    let acc = `doc:${doc.docId}|style:${doc.renderStyle}|zEpoch:${doc.zEpoch ?? 1}|`;
    for (const id of ids) {
      const el = doc.elements[id];
      const lbl = el.label?.text ?? '';
      acc += `${el.id}:${el.type}:${q2(el.x).toFixed(2)}:${q2(el.y).toFixed(2)}:${q2(el.width).toFixed(2)}:${q2(el.height).toFixed(2)}:${el.zIndex}:${el.parentId}:${el.style.fill ?? ''}:${lbl}|`;
    }
    return sha256Hex(acc);
  }
}

function toFiniteNumber(v: unknown, fallback = 0): number {
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback;
}

function applyProjectedField(el: SceneElement, fk: string, val: unknown): void {
  switch (fk) {
    case 'x':
      el.x = toFiniteNumber(val);
      return;
    case 'y':
      el.y = toFiniteNumber(val);
      return;
    case 'width':
      el.width = toFiniteNumber(val);
      return;
    case 'height':
      el.height = toFiniteNumber(val);
      return;
    case 'angle':
      el.angle = toFiniteNumber(val);
      return;
    case 'opacity':
      el.opacity = toFiniteNumber(val, 1);
      return;
    case 'zIndex':
      if (typeof val === 'string') el.zIndex = val;
      return;
    case 'parentId':
      if (typeof val === 'string') el.parentId = val;
      return;
    case 'laneId':
      if (typeof val === 'string') el.laneId = val;
      return;
    case 'locked':
      if (typeof val === 'boolean') el.locked = val;
      return;
    case 'collapsed':
      if (typeof val === 'boolean') el.collapsed = val;
      return;
    case 'roughSeed':
      el.roughSeed = Math.max(1, Math.floor(toFiniteNumber(val, el.roughSeed)));
      return;
    case 'componentRef':
      el.componentRef = val as SceneElement['componentRef'];
      return;
    case 'computedTextLayout':
      el.computedTextLayout = val as SceneElement['computedTextLayout'];
      return;
  }

  if (fk.startsWith('style.')) {
    const k = fk.slice(6) as keyof ElementStyle;
    (el.style as Record<string, unknown>)[k] = val;
  } else if (fk.startsWith('label.')) {
    if (!el.label) {
      el.label = {
        text: '',
        fontSize: 14,
        fontWeight: 500,
        lineHeight: 1.4,
        textAlign: 'center',
        verticalAlign: 'middle',
      };
    }
    const k = fk.slice(6) as keyof ElementLabel;
    (el.label as unknown as Record<string, unknown>)[k] = val;
  } else if (fk.startsWith('props.')) {
    el.props[fk.slice(6)] = val;
  } else if (fk.startsWith('metadata.')) {
    if (!el.metadata) el.metadata = {};
    el.metadata[fk.slice(9)] = val;
  }
}

// ── DFGS Zstd Snapshot Decoder (powered by pure JS MIT fzstd) ────────────────

export interface DecodedSnapshot {
  baseSeq: number;
  baseState: SerializedLWWDocumentState;
  rawBytes: number;
  isRollback?: boolean;
  flags?: number;
  hasTailDelta?: boolean;
}

/**
 * Packs a canonical 28-byte Big-Endian "DFGS" binary snapshot frame matching Go
 * internal/collab/protocol.go EncodeBinarySnapshotFrame (D04 §5.1.3):
 *   DFGS[4] + Ver[1] + Flags[1] + ExtLen[2] + BaseSeq[8] + RawLen[4] + CompLen[4] + CRC32(payload)[4] + Ext[extLen] + Payload[compLen]
 */
export function encodeSnapshotFrame(
  baseSeq: number,
  flags: number,
  rawLen: number,
  payload: Uint8Array,
  extBytes?: Uint8Array,
): Uint8Array {
  const extLen = extBytes ? extBytes.byteLength : 0;
  if (extLen > 0xffff) {
    throw new Error('DFG_COL_INVALID_FRAME: extLen exceeds uint16 max');
  }
  const frame = new Uint8Array(SNAPSHOT_FRAME_HEADER_LEN + extLen + payload.byteLength);
  frame[0] = 0x44; // 'D'
  frame[1] = 0x46; // 'F'
  frame[2] = 0x47; // 'G'
  frame[3] = 0x53; // 'S'
  frame[4] = SNAPSHOT_FRAME_VERSION;
  frame[5] = flags & 0xff;
  const dv = new DataView(frame.buffer, frame.byteOffset, frame.byteLength);
  dv.setUint16(6, extLen, false);
  const safeSeq = Math.max(0, Math.floor(baseSeq));
  const seqHi = Math.floor(safeSeq / 0x100000000) >>> 0;
  const seqLo = safeSeq >>> 0;
  dv.setUint32(8, seqHi, false);
  dv.setUint32(12, seqLo, false);
  dv.setUint32(16, rawLen >>> 0, false);
  dv.setUint32(20, payload.byteLength >>> 0, false);
  dv.setUint32(24, crc32(payload), false);
  if (extBytes && extLen > 0) {
    frame.set(extBytes, SNAPSHOT_FRAME_HEADER_LEN);
  }
  frame.set(payload, SNAPSHOT_FRAME_HEADER_LEN + extLen);
  return frame;
}

/**
 * Decodes either:
 * 1) Canonical D04 §5.1.3 28-byte Big-Endian "DFGS" binary snapshot frame:
 *    DFGS[4] + Ver[1] + Flags[1] + ExtLen[2] + BaseSeq[8] + RawLen[4] + CompLen[4] + CRC32(compressed)[4] + Ext + Payload
 * 2) Raw Zstd compressed JSON bytes (magic 0x28 0xB5 0x2F 0xFD)
 * 3) Raw UTF-8 JSON bytes
 */
export function decodeSnapshotPayload(bytes: Uint8Array): DecodedSnapshot {
  let jsonBytes: Uint8Array;
  let hasDfgsHeader = false;
  let headerBaseSeq = 0;
  let headerFlags = 0;
  let headerIsRollback = false;
  let headerHasTailDelta = false;

  const hasDfgsMagic =
    bytes.length >= 4 &&
    bytes[0] === 0x44 && // 'D'
    bytes[1] === 0x46 && // 'F'
    bytes[2] === 0x47 && // 'G'
    bytes[3] === 0x53; // 'S'

  if (hasDfgsMagic) {
    if (bytes.length < SNAPSHOT_FRAME_HEADER_LEN) {
      throw new Error('DFG_COL_INVALID_FRAME: snapshot frame shorter than 28-byte DFGS header');
    }
    const dv = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    const version = bytes[4];
    if (version !== SNAPSHOT_FRAME_VERSION) {
      throw new Error(`DFG_COL_INVALID_FRAME: unsupported DFGS snapshot frame version ${version}`);
    }
    headerFlags = bytes[5];
    const extLen = dv.getUint16(6, false);
    const seqHi = dv.getUint32(8, false);
    const seqLo = dv.getUint32(12, false);
    headerBaseSeq = seqHi * 0x100000000 + seqLo;
    const rawLen = dv.getUint32(16, false);
    const compLen = dv.getUint32(20, false);
    const expectedCrc = dv.getUint32(24, false);

    // OOM guard BEFORE decompression
    if (rawLen > MAX_SNAPSHOT_RAW_BYTES) {
      throw new Error('DFG_COL_SNAPSHOT_TOO_LARGE: rawLen exceeds 32MB limit');
    }

    const payloadOffset = SNAPSHOT_FRAME_HEADER_LEN + extLen;
    if (bytes.byteLength !== payloadOffset + compLen) {
      throw new Error('DFG_COL_SNAPSHOT_CORRUPTED: DFGS payload length mismatch');
    }

    const compressed = bytes.subarray(payloadOffset, payloadOffset + compLen);
    if (crc32(compressed) !== expectedCrc) {
      throw new Error('DFG_COL_SNAPSHOT_CORRUPTED: DFGS compressed payload CRC32 mismatch');
    }

    const isZstdFlag = (headerFlags & SNAPSHOT_FLAG_ZSTD_COMPRESSED) !== 0;
    const isZstdMagic =
      compressed.length >= 4 &&
      compressed[0] === 0x28 &&
      compressed[1] === 0xb5 &&
      compressed[2] === 0x2f &&
      compressed[3] === 0xfd;

    if (isZstdFlag || isZstdMagic) {
      jsonBytes = fzstdDecompress(compressed);
    } else {
      jsonBytes = compressed;
    }

    if (jsonBytes.byteLength > MAX_SNAPSHOT_RAW_BYTES) {
      throw new Error('DFG_COL_SNAPSHOT_TOO_LARGE: decompressed payload exceeds 32MB limit');
    }
    if (rawLen > 0 && jsonBytes.byteLength !== rawLen) {
      throw new Error('DFG_COL_SNAPSHOT_CORRUPTED: DFGS decompressed length mismatch');
    }

    hasDfgsHeader = true;
    headerIsRollback = (headerFlags & SNAPSHOT_FLAG_ROLLBACK_RESET) !== 0;
    headerHasTailDelta = (headerFlags & SNAPSHOT_FLAG_HAS_TAIL_DELTA) !== 0;
  } else if (
    bytes.length >= 4 &&
    bytes[0] === 0x28 &&
    bytes[1] === 0xb5 &&
    bytes[2] === 0x2f &&
    bytes[3] === 0xfd
  ) {
    jsonBytes = fzstdDecompress(bytes);
    if (jsonBytes.byteLength > MAX_SNAPSHOT_RAW_BYTES) {
      throw new Error('DFG_COL_SNAPSHOT_TOO_LARGE: decompressed payload exceeds 32MB');
    }
  } else {
    if (bytes.byteLength > MAX_SNAPSHOT_RAW_BYTES) {
      throw new Error('DFG_COL_SNAPSHOT_TOO_LARGE: raw snapshot exceeds 32MB');
    }
    jsonBytes = bytes;
  }

  const text = new TextDecoder().decode(jsonBytes);
  const parsed = JSON.parse(text) as SerializedLWWDocumentState;
  const parsedSeq = parsed.baseSeq ?? parsed.seq ?? 0;
  const baseSeq = hasDfgsHeader && headerBaseSeq > 0 ? headerBaseSeq : parsedSeq;
  const isRollback = headerIsRollback || parsed.reason === 'rollback';

  return {
    baseSeq,
    baseState: parsed,
    rawBytes: jsonBytes.byteLength,
    isRollback,
    flags: hasDfgsHeader ? headerFlags : undefined,
    hasTailDelta: headerHasTailDelta,
  };
}

// ── Paste / Batch Auto-Chunking (<= 100 mutations AND <= 180 KB WS frame) ────

export interface ChunkingContext {
  tenantId: string;
  docId: string;
  clientId: string;
  baseSeq: number;
  txId: string;
  opKind: OpKind;
  hlcClock: ClientHLC;
  nowMs?: number;
  initialHlc?: string;
}

export interface ChunkedOpBatch {
  record: PendingOpRecord;
  frame: WSFrame<OpBatchPayload>;
  serializedFrameBytes: number;
}

let chunkSeqCounter = 0;

function nextLocalId(prefix: string): string {
  chunkSeqCounter = (chunkSeqCounter + 1) % 1_000_000;
  const ts = Date.now().toString(36).padStart(9, '0');
  const seq = chunkSeqCounter.toString(36).padStart(7, '0');
  return `${prefix}_${ts}${seq}`;
}

/**
 * Splits large paste / batch mutations into WS-safe chunks:
 * - Strictly <= 100 mutations per chunk
 * - Strictly <= 180 KB serialized WS frame JSON per chunk (preventing WS 1009 poison pill)
 * - All chunks share the exact same txId for 1-step Ctrl+Z undo.
 */
export function enqueueMutationsWithChunking(
  mutations: readonly Mutation[],
  ctx: ChunkingContext,
): ChunkedOpBatch[] {
  if (mutations.length === 0) return [];
  const nowMs = ctx.nowMs ?? Date.now();
  const results: ChunkedOpBatch[] = [];

  const buildFrame = (chunk: Mutation[], clientOpId: string, hlc: string): WSFrame<OpBatchPayload> => ({
    v: 1,
    type: 'op.batch',
    docId: ctx.docId,
    clientId: ctx.clientId,
    seq: 0,
    ts: nowMs,
    payload: {
      clientOpId,
      txId: ctx.txId,
      opKind: ctx.opKind,
      hlc,
      mutations: chunk,
    },
  });

  // Measure empty envelope overhead
  const sampleClientOpId = nextLocalId('cop');
  const sampleHlc = ctx.hlcClock.currentString() || formatHLC({ pt: nowMs, lc: 0, nodeId: ctx.clientId });
  const overheadBytes = utf8ByteLength(JSON.stringify(buildFrame([], sampleClientOpId, sampleHlc))) + 64;

  let currentChunk: Mutation[] = [];
  let currentBytes = overheadBytes;

  const flushChunk = (): void => {
    if (currentChunk.length === 0) return;
    const clientOpId = nextLocalId('cop');
    const hlc = results.length === 0 && ctx.initialHlc ? ctx.initialHlc : ctx.hlcClock.tick(nowMs);
    const frame = buildFrame(currentChunk, clientOpId, hlc);
    const frameJson = JSON.stringify(frame);
    const serializedFrameBytes = utf8ByteLength(frameJson);
    if (serializedFrameBytes > MAX_CHUNK_FRAME_BYTES) {
      throw new Error('DFG_WEB_CLIPBOARD_LIMIT_EXCEEDED: chunk exceeds 180KB WS safety ceiling');
    }
    const record: PendingOpRecord = {
      localOpId: `lop_${clientOpId}`,
      tenantId: ctx.tenantId,
      docId: ctx.docId,
      clientId: ctx.clientId,
      clientOpId,
      txId: ctx.txId,
      opKind: ctx.opKind,
      baseSeq: ctx.baseSeq,
      hlc,
      mutationsJson: JSON.stringify(currentChunk),
      status: 'queued',
      retryCount: 0,
      createdAt: nowMs,
    };
    results.push({ record, frame, serializedFrameBytes });
    currentChunk = [];
    currentBytes = overheadBytes;
  };

  for (let i = 0; i < mutations.length; i++) {
    const mut = mutations[i];
    const mutBytes = utf8ByteLength(JSON.stringify(mut)) + 2; // comma + margin
    if (overheadBytes + mutBytes > MAX_CHUNK_FRAME_BYTES) {
      throw new Error('DFG_WEB_CLIPBOARD_LIMIT_EXCEEDED: single mutation exceeds 180KB limit');
    }
    if (
      currentChunk.length >= MAX_CHUNK_MUTATIONS ||
      (currentChunk.length > 0 && currentBytes + mutBytes > MAX_CHUNK_FRAME_BYTES)
    ) {
      flushChunk();
    }
    currentChunk.push(mut);
    currentBytes += mutBytes;
  }
  flushChunk();

  return results;
}

// ── Sanitize-on-Rebase (D07 §6.5.1) ──────────────────────────────────────────

export interface RebaseResult {
  state: LWWDocumentState;
  baseSeq: number;
  sanitizedPending: PendingOpRecord[];
  droppedOpIds: string[];
  sanitizedOrphanCount: number;
}

export function rebasePendingOpsOnSnapshot(
  decoded: DecodedSnapshot,
  pendingOps: readonly PendingOpRecord[],
  reason: 'init' | 'resync' | 'rollback',
  undoManager?: PerUserUndoManager,
  hlcClock?: ClientHLC,
): RebaseResult {
  const state = LWWDocumentState.fromSerialized(decoded.baseState);
  if (decoded.baseSeq > 0) {
    state.seq = decoded.baseSeq;
  }
  if (hlcClock && state.roomHLC) {
    hlcClock.receive(state.roomHLC);
  }
  const effectiveRollback = reason === 'rollback' || decoded.isRollback === true;
  if (effectiveRollback) {
    undoManager?.clearOnRollback();
    return {
      state,
      baseSeq: decoded.baseSeq,
      sanitizedPending: [],
      droppedOpIds: pendingOps.map((r) => r.localOpId),
      sanitizedOrphanCount: 0,
    };
  }

  const sanitizedPending: PendingOpRecord[] = [];
  const droppedOpIds: string[] = [];
  let sanitizedOrphanCount = 0;

  // Replay pendingOps in strict createdAt FIFO order
  const ordered = [...pendingOps].sort((a, b) => a.createdAt - b.createdAt);

  for (const origRecord of ordered) {
    const record: PendingOpRecord = { ...origRecord };
    const mutations = JSON.parse(record.mutationsJson) as Mutation[];
    const cleanedMutations: Mutation[] = [];

    for (const rawMut of mutations) {
      const mut: Mutation = deepCloneValue(rawMut);
      // Pre-Rebase Sanitize: elevate dangling parentId to root "" and clear laneId
      if ((mut.kind === 'upsert_element' || mut.kind === 'set_fields') && mut.fields) {
        const pid = mut.fields['parentId'];
        if (typeof pid === 'string' && pid !== '' && !state.isActiveContainer(pid)) {
          mut.fields['parentId'] = '';
          if ('laneId' in mut.fields) {
            mut.fields['laneId'] = '';
          }
          sanitizedOrphanCount++;
        }
      }
      const merged = state.applyMutationLWW(mut, record.hlc);
      if (merged.effectiveFieldCount > 0) {
        cleanedMutations.push(mut);
      }
    }

    if (cleanedMutations.length > 0) {
      record.mutationsJson = JSON.stringify(cleanedMutations);
      sanitizedPending.push(record);
    } else {
      droppedOpIds.push(record.localOpId);
    }
  }

  return {
    state,
    baseSeq: decoded.baseSeq,
    sanitizedPending,
    droppedOpIds,
    sanitizedOrphanCount,
  };
}

// ── Per-User Inverse Op Stack Undo/Redo Manager (D04 §6.6 / D07 §6.3.3) ──────

function pushWithCap<T>(stack: T[], item: T, cap = MAX_UNDO_DEPTH): void {
  stack.push(item);
  while (stack.length > cap) {
    stack.shift();
  }
}

export function snapshotBeforeDeltas(
  localState: LWWDocumentState,
  mutations: readonly Mutation[],
  afterHLC: string,
  clientOpId?: string,
): FieldUndoDelta[] {
  const deltas: FieldUndoDelta[] = [];
  for (const mut of mutations) {
    const er = localState.elements.get(mut.elementId);
    if (mut.kind === 'delete_element') {
      deltas.push({
        elementId: mut.elementId,
        fieldPath: '__deleted__',
        beforeVal: er ? Boolean(er.deleted.value) : false,
        beforeExists: Boolean(er),
        afterVal: true,
        afterHLC,
        ...(clientOpId !== undefined ? { clientOpId } : {}),
      });
    } else if (mut.kind === 'revive_element' || mut.kind === 'upsert_element') {
      const existed = Boolean(er) && er!.deleted.value !== true;
      deltas.push({
        elementId: mut.elementId,
        fieldPath: '__deleted__',
        beforeVal: er ? Boolean(er.deleted.value) : true,
        beforeExists: existed,
        afterVal: false,
        afterHLC,
        ...(clientOpId !== undefined ? { clientOpId } : {}),
      });
      if (mut.fields) {
        for (const [fk, fv] of Object.entries(mut.fields)) {
          const curReg = localState.getFieldRegister(mut.elementId, fk);
          deltas.push({
            elementId: mut.elementId,
            fieldPath: fk,
            beforeVal: curReg ? deepCloneValue(curReg.value) : undefined,
            beforeExists: Boolean(curReg) && existed,
            afterVal: deepCloneValue(fv),
            afterHLC,
            ...(clientOpId !== undefined ? { clientOpId } : {}),
          });
        }
      }
    } else if (mut.kind === 'set_fields' && mut.fields) {
      for (const [fk, fv] of Object.entries(mut.fields)) {
        const curReg = localState.getFieldRegister(mut.elementId, fk);
        deltas.push({
          elementId: mut.elementId,
          fieldPath: fk,
          beforeVal: curReg ? deepCloneValue(curReg.value) : undefined,
          beforeExists: Boolean(curReg),
          afterVal: deepCloneValue(fv),
          afterHLC,
          ...(clientOpId !== undefined ? { clientOpId } : {}),
        });
      }
    }
  }
  return deltas;
}

/**
 * Checks whether a newly created element has been edited or wired by a peer (D04 §6.6.2 fix #1).
 */
export function isCreatedElementTaintedByPeer(
  localState: LWWDocumentState,
  elementId: string,
  selfClientId: string,
  selfActorId: string,
): boolean {
  const elem = localState.elements.get(elementId);
  if (!elem) return true;

  const isForeignRegister = (reg: FieldRegister): boolean => {
    if (!reg.hlc) return false;
    const nodeId = parseHLC(reg.hlc).nodeId;
    return nodeId !== selfClientId && reg.actorId !== selfActorId;
  };

  if (isForeignRegister(elem.zIndex)) return true;
  for (const reg of elem.fields.values()) {
    if (isForeignRegister(reg)) return true;
  }

  // Check if any active edge created by a peer connects to/from this element
  for (const other of localState.elements.values()) {
    if (other.deleted.value === true || other.type !== 'edge') continue;
    const src = other.fields.get('props.sourceId')?.value;
    const dst = other.fields.get('props.targetId')?.value;
    if (src === elementId || dst === elementId) {
      if (other.createdHLC) {
        const edgeNodeId = parseHLC(other.createdHLC).nodeId;
        if (edgeNodeId !== selfClientId && other.createdBy !== selfActorId) {
          return true;
        }
      }
    }
  }
  return false;
}

export class PerUserUndoManager {
  public readonly undoStack: UndoTransaction[] = [];
  public readonly redoStack: UndoTransaction[] = [];
  public selfClientId: string;
  public readonly selfActorId: string;
  private readonly pendingClientOpTxMap = new Map<string, string>(); // clientOpId -> txId

  constructor(selfClientId: string, selfActorId: string) {
    this.selfClientId = selfClientId;
    this.selfActorId = selfActorId;
  }

  public setSelfClientId(clientId: string): void {
    const trimmed = clientId.trim();
    if (trimmed) {
      this.selfClientId = trimmed;
    }
  }

  public get canUndo(): boolean {
    return this.undoStack.length > 0;
  }

  public get canRedo(): boolean {
    return this.redoStack.length > 0;
  }

  public get depth(): number {
    return this.undoStack.length;
  }

  public bindClientOpToTx(clientOpId: string, txId: string): void {
    this.pendingClientOpTxMap.set(clientOpId, txId);
  }

  public recordLocalTransaction(tx: UndoTransaction): void {
    // 500ms coalesce for continuous nudges (e.g. arrow keys)
    if (tx.coalesceKey && this.undoStack.length > 0) {
      const top = this.undoStack[this.undoStack.length - 1];
      if (top.coalesceKey === tx.coalesceKey && tx.createdAt - top.createdAt <= 500) {
        // Merge: keep original beforeVal/beforeExists, update afterVal/afterHLC
        for (const d of tx.deltas) {
          const existing = top.deltas.find(
            (x) => x.elementId === d.elementId && x.fieldPath === d.fieldPath,
          );
          if (existing) {
            existing.afterVal = d.afterVal;
            existing.afterHLC = d.afterHLC;
            if (d.clientOpId !== undefined) {
              existing.clientOpId = d.clientOpId;
            }
          } else {
            top.deltas.push(d);
          }
        }
        top.createdAt = tx.createdAt;
        this.redoStack.length = 0;
        return;
      }
    }
    pushWithCap(this.undoStack, tx, MAX_UNDO_DEPTH);
    this.redoStack.length = 0;
  }

  /**
   * Backfills authoritative effectiveHlc from op.ack into matching chunk deltas ONLY
   * (by clientOpId), strips overriddenFields, and rewrites matching localState registers
   * whose HLC was clamped/shifted by the server (D07 §5.3.1 & §6.3.3).
   */
  public handleOpAck(
    ack: OpAckPayload,
    localStateOrTxId?: LWWDocumentState | string,
    explicitTxIdArg?: string,
  ): void {
    const localState =
      localStateOrTxId instanceof LWWDocumentState ? localStateOrTxId : undefined;
    const explicitTxId =
      typeof localStateOrTxId === 'string' ? localStateOrTxId : explicitTxIdArg;

    const txId = explicitTxId ?? this.pendingClientOpTxMap.get(ack.clientOpId);
    this.pendingClientOpTxMap.delete(ack.clientOpId);
    if (!txId || !ack.accepted) return;

    const overridden = new Set<string>();
    for (const item of ack.overriddenFields ?? []) {
      if (typeof item === 'string') {
        const sep = item.indexOf(':');
        if (sep > 0) {
          overridden.add(`${item.slice(0, sep)}::${item.slice(sep + 1)}`);
        }
      } else if (item && typeof item.elementId === 'string' && typeof item.fieldPath === 'string') {
        overridden.add(`${item.elementId}::${item.fieldPath}`);
      }
    }

    const tx =
      this.undoStack.find((t) => t.txId === txId) ??
      this.redoStack.find((t) => t.txId === txId);
    if (!tx) return;

    const nextDeltas: FieldUndoDelta[] = [];
    for (let i = 0; i < tx.deltas.length; i++) {
      const d = tx.deltas[i];
      // Multi-chunk isolation: ONLY touch deltas belonging to ack.clientOpId
      // (or legacy un-tagged deltas when clientOpId is undefined).
      const matchesChunk =
        d.clientOpId !== undefined ? d.clientOpId === ack.clientOpId : true;
      if (!matchesChunk) {
        nextDeltas.push(d);
        continue;
      }

      if (overridden.has(`${d.elementId}::${d.fieldPath}`)) {
        continue;
      }

      const origLocalHlc = d.afterHLC;
      if (localState && ack.effectiveHlc && origLocalHlc !== ack.effectiveHlc) {
        const er = localState.elements.get(d.elementId);
        if (er) {
          if (d.fieldPath === '__deleted__') {
            if (er.deleted.hlc === origLocalHlc) {
              er.deleted.hlc = ack.effectiveHlc;
            }
            if (er.createdHLC === origLocalHlc) {
              er.createdHLC = ack.effectiveHlc;
            }
          } else if (d.fieldPath === '__zIndex__' || d.fieldPath === 'zIndex') {
            if (er.zIndex.hlc === origLocalHlc) {
              er.zIndex.hlc = ack.effectiveHlc;
            }
            const fz = er.fields.get('zIndex');
            if (fz && fz.hlc === origLocalHlc) {
              fz.hlc = ack.effectiveHlc;
            }
          } else {
            const reg = er.fields.get(d.fieldPath);
            if (reg && reg.hlc === origLocalHlc) {
              reg.hlc = ack.effectiveHlc;
            }
          }
        }
      }

      nextDeltas.push({ ...d, afterHLC: ack.effectiveHlc });
    }
    tx.deltas = nextDeltas;
  }

  /**
   * Handles remote op.batch broadcast (D04 §6.6.1 fix #3):
   * - Advances local HLC
   * - If opKind is 'ai_patch' or 'layout_batch' AND owned by selfActorId,
   *   snapshots beforeVal BEFORE applying and pushes onto undoStack for 1-click Ctrl+Z!
   * - Teammate ops NEVER clear local undoStack/redoStack.
   */
  public onRemoteOpBatch(
    batch: RemoteOpBatch,
    localState: LWWDocumentState,
    hlcClock: ClientHLC,
  ): void {
    hlcClock.receive(batch.effectiveHlc);

    const ownerId = batch.txOwnerUserId || batch.actorId;
    const isSelfServerOp =
      (batch.opKind === 'ai_patch' || batch.opKind === 'layout_batch') &&
      ownerId === this.selfActorId;

    let capturedDeltas: FieldUndoDelta[] | null = null;
    if (isSelfServerOp) {
      capturedDeltas = snapshotBeforeDeltas(localState, batch.effectiveMutations, batch.effectiveHlc);
    }

    localState.applyMutations(batch.effectiveMutations, batch.effectiveHlc, ownerId);

    if (capturedDeltas && capturedDeltas.length > 0) {
      pushWithCap(
        this.undoStack,
        {
          txId: batch.txId,
          actorId: this.selfActorId,
          txOwnerUserId: this.selfActorId,
          opKind: batch.opKind,
          label: batch.opKind === 'ai_patch' ? '应用 AI 架构补丁' : '自动布局重排',
          deltas: capturedDeltas,
          createdAt: Date.now(),
        },
        MAX_UNDO_DEPTH,
      );
      this.redoStack.length = 0;
    }
  }

  /**
   * Clears both stacks on Time-Machine rollback snapshot (D04 §6.6.1 fix #4).
   */
  public clearOnRollback(): void {
    this.undoStack.length = 0;
    this.redoStack.length = 0;
  }

  /**
   * Executes Per-User Undo without ever reverting teammate edits (D04 §6.6.2).
   */
  public undo(localState: LWWDocumentState, hlcClock: ClientHLC, nowMs = Date.now()): UndoExecutionResult {
    if (this.undoStack.length === 0) {
      return { status: 'empty', appliedCount: 0, skippedCount: 0, skippedTaintedCreates: 0, mutations: [] };
    }

    let totalSkipped = 0;
    let skippedTaintedCreates = 0;

    while (this.undoStack.length > 0) {
      const tx = this.undoStack.pop()!;
      const inverseMutations: Mutation[] = [];
      const redoDeltas: FieldUndoDelta[] = [];
      const newHLC = hlcClock.tick(nowMs);

      const createdInTx = new Set<string>();
      for (const d of tx.deltas) {
        if (d.fieldPath === '__deleted__' && (d.beforeVal === true || !d.beforeExists)) {
          createdInTx.add(d.elementId);
        }
      }

      for (let i = tx.deltas.length - 1; i >= 0; i--) {
        const d = tx.deltas[i];
        const curReg = localState.getFieldRegister(d.elementId, d.fieldPath);
        if (!curReg || curReg.hlc !== d.afterHLC) {
          totalSkipped++;
          continue;
        }

        if (d.fieldPath === '__deleted__') {
          const isUndoCreate = d.beforeVal === true || !d.beforeExists;
          if (isUndoCreate) {
            if (isCreatedElementTaintedByPeer(localState, d.elementId, this.selfClientId, this.selfActorId)) {
              totalSkipped++;
              skippedTaintedCreates++;
              continue;
            }
            inverseMutations.push({ kind: 'delete_element', elementId: d.elementId });
          } else {
            inverseMutations.push({ kind: 'revive_element', elementId: d.elementId });
          }
          redoDeltas.push({
            elementId: d.elementId,
            fieldPath: '__deleted__',
            beforeVal: d.afterVal,
            beforeExists: true,
            afterVal: isUndoCreate,
            afterHLC: newHLC,
          });
        } else {
          // Protect Redo: do not wipe attributes of newly created element on undo-create
          if (!d.beforeExists) continue;
          if (
            createdInTx.has(d.elementId) &&
            isCreatedElementTaintedByPeer(localState, d.elementId, this.selfClientId, this.selfActorId)
          ) {
            continue;
          }
          inverseMutations.push({
            kind: 'set_fields',
            elementId: d.elementId,
            fields: { [d.fieldPath]: d.beforeVal },
          });
          redoDeltas.push({
            elementId: d.elementId,
            fieldPath: d.fieldPath,
            beforeVal: d.afterVal,
            beforeExists: true,
            afterVal: d.beforeVal,
            afterHLC: newHLC,
          });
        }
      }

      if (inverseMutations.length > 0) {
        localState.applyMutations(inverseMutations, newHLC, this.selfActorId);
        pushWithCap(
          this.redoStack,
          {
            txId: `${tx.txId}_redo`,
            actorId: this.selfActorId,
            txOwnerUserId: this.selfActorId,
            opKind: 'user',
            label: tx.label,
            deltas: redoDeltas,
            createdAt: nowMs,
          },
          MAX_UNDO_DEPTH,
        );
        return {
          status: 'applied',
          appliedCount: inverseMutations.length,
          skippedCount: totalSkipped,
          skippedTaintedCreates,
          txId: `${tx.txId}_undo`,
          mutations: inverseMutations,
          hlc: newHLC,
        };
      }
    }

    return {
      status: 'skipped_all',
      appliedCount: 0,
      skippedCount: totalSkipped,
      skippedTaintedCreates,
      mutations: [],
    };
  }

  public redo(localState: LWWDocumentState, hlcClock: ClientHLC, nowMs = Date.now()): UndoExecutionResult {
    if (this.redoStack.length === 0) {
      return { status: 'empty', appliedCount: 0, skippedCount: 0, skippedTaintedCreates: 0, mutations: [] };
    }

    let totalSkipped = 0;

    while (this.redoStack.length > 0) {
      const tx = this.redoStack.pop()!;
      const redoMutations: Mutation[] = [];
      const undoDeltas: FieldUndoDelta[] = [];
      const newHLC = hlcClock.tick(nowMs);

      for (let i = tx.deltas.length - 1; i >= 0; i--) {
        const d = tx.deltas[i];
        const curReg = localState.getFieldRegister(d.elementId, d.fieldPath);
        if (!curReg || curReg.hlc !== d.afterHLC) {
          totalSkipped++;
          continue;
        }
        if (d.fieldPath === '__deleted__') {
          const reviving = d.beforeVal === false;
          redoMutations.push({
            kind: reviving ? 'revive_element' : 'delete_element',
            elementId: d.elementId,
          });
          undoDeltas.push({
            elementId: d.elementId,
            fieldPath: '__deleted__',
            beforeVal: d.afterVal,
            beforeExists: true,
            afterVal: d.beforeVal,
            afterHLC: newHLC,
          });
        } else {
          redoMutations.push({
            kind: 'set_fields',
            elementId: d.elementId,
            fields: { [d.fieldPath]: d.beforeVal },
          });
          undoDeltas.push({
            elementId: d.elementId,
            fieldPath: d.fieldPath,
            beforeVal: d.afterVal,
            beforeExists: true,
            afterVal: d.beforeVal,
            afterHLC: newHLC,
          });
        }
      }

      if (redoMutations.length > 0) {
        localState.applyMutations(redoMutations, newHLC, this.selfActorId);
        pushWithCap(
          this.undoStack,
          {
            txId: `${tx.txId}_undo`,
            actorId: this.selfActorId,
            txOwnerUserId: this.selfActorId,
            opKind: 'user',
            label: tx.label,
            deltas: undoDeltas,
            createdAt: nowMs,
          },
          MAX_UNDO_DEPTH,
        );
        return {
          status: 'applied',
          appliedCount: redoMutations.length,
          skippedCount: totalSkipped,
          skippedTaintedCreates: 0,
          txId: `${tx.txId}_redo`,
          mutations: redoMutations,
          hlc: newHLC,
        };
      }
    }

    return {
      status: 'skipped_all',
      appliedCount: 0,
      skippedCount: totalSkipped,
      skippedTaintedCreates: 0,
      mutations: [],
    };
  }
}
