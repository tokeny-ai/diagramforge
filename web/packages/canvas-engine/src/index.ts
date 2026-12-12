// DiagramForge Headless Canvas Engine — Unified Facade & Exports
// Strictly pure TypeScript: zero React / ReactDOM / Tailwind / Zustand / UI framework imports.

export * from './types.ts';
export * from './spatial.ts';
export * from './layout.ts';
export * from './crdt.ts';
export * from './renderer.ts';

import {
  CameraState,
  CanvasPerfStats,
  ComputedTextLayout,
  Mutation,
  OpAckPayload,
  OpKind,
  PendingOpRecord,
  Point,
  PresenceUpdatePayload,
  PresentationState,
  RenderStyle,
  SceneDocument,
  SceneElement,
  ToolMode,
  UndoExecutionResult,
  UndoTransaction,
  WatermarkRenderPolicy,
  clamp,
  fnv1a32,
  q2,
  resolveLabelPadding,
  sanitizeCoord,
} from './types.ts';
import { DualSpatialIndex, HitResult, getEdgePolyline } from './spatial.ts';
import {
  LayoutDirection,
  LayoutEdge,
  LayoutNode,
  QUERY_BBOX_RETRY_PADDING,
  SubtreeDirection,
  applyManualSegmentDrag,
  rectToObstacleBox,
  routeSingleEdgeOrthogonal,
  sugiyamaLayout,
  tidySubtreeLayout,
} from './layout.ts';
import {
  ChunkedOpBatch,
  ClientHLC,
  DecodedSnapshot,
  LWWDocumentState,
  PerUserUndoManager,
  RebaseResult,
  decodeSnapshotPayload,
  enqueueMutationsWithChunking,
  rebasePendingOpsOnSnapshot,
  snapshotBeforeDeltas,
} from './crdt.ts';
import {
  CanvasRenderer,
  CanvasSurfaceAdapter,
  PresentationController,
  clampRenderDpr,
  computeTextLayout,
  createHeadlessSurfaceAdapter,
  resolveLodTier,
} from './renderer.ts';

export interface CanvasEngineConfig {
  docId: string;
  tenantId: string;
  actorId: string;
  clientId: string;
  readOnly?: boolean;
  initialStyle?: RenderStyle;
  maxElementsPerDoc?: number;
  surface?: CanvasSurfaceAdapter;
  watermarkPolicy?: WatermarkRenderPolicy | null;
}

export interface CanvasEngineEventMap {
  'web.op.committed': {
    txId: string;
    opKind: OpKind;
    label: string;
    hlc: string;
    mutations: Mutation[];
    chunks: ChunkedOpBatch[];
  };
  'web.selection.changed': {
    selectedIds: string[];
  };
  'web.viewport.changed': {
    x: number;
    y: number;
    zoom: number;
    lodTier: 'high' | 'mid' | 'low';
  };
  'web.render.style_changed': {
    prevStyle: RenderStyle;
    nextStyle: RenderStyle;
    switchMs: number;
  };
  'web.presenter.state_changed': PresentationState;
  'web.history.stack_changed': {
    canUndo: boolean;
    canRedo: boolean;
    depth: number;
  };
  'web.engine.error_occurred': {
    code: string;
    reason: string;
    message: string;
    recoverable: boolean;
  };
}

let txSeq = 0;
function nextTxId(): string {
  txSeq = (txSeq + 1) % 1_000_000;
  return `tx_${Date.now().toString(36).padStart(9, '0')}${txSeq.toString(36).padStart(7, '0')}`;
}

export class CanvasEngine {
  public readonly docId: string;
  public readonly tenantId: string;
  public readonly actorId: string;
  public clientId: string;
  public readonly readOnly: boolean;
  public maxElementsPerDoc: number;

  public readonly surface: CanvasSurfaceAdapter;
  public readonly hlcClock: ClientHLC;
  public readonly spatial: DualSpatialIndex;
  public readonly renderer: CanvasRenderer;
  public readonly presenter: PresentationController;
  public readonly undoManager: PerUserUndoManager;

  public crdtState: LWWDocumentState;
  public readonly elements = new Map<string, SceneElement>();
  public readonly camera: CameraState;
  public activeTool: ToolMode = 'select';

  private rafId: number | null = null;
  private mounted = false;
  private readonly listeners = new Map<keyof CanvasEngineEventMap, Set<(payload: unknown) => void>>();

  constructor(config: CanvasEngineConfig) {
    this.docId = config.docId;
    this.tenantId = config.tenantId;
    this.actorId = config.actorId;
    this.clientId = config.clientId;
    this.readOnly = Boolean(config.readOnly);
    this.maxElementsPerDoc = config.maxElementsPerDoc ?? 20_000;

    this.surface = config.surface ?? createHeadlessSurfaceAdapter(1920, 1080, 2.0);
    const vp = this.surface.getViewportSize();
    this.camera = {
      x: 0,
      y: 0,
      zoom: 1,
      width: vp.width,
      height: vp.height,
      dpr: vp.dpr,
      renderDpr: clampRenderDpr(vp.dpr),
    };

    this.hlcClock = new ClientHLC(this.clientId);
    this.crdtState = new LWWDocumentState(this.docId);
    this.spatial = new DualSpatialIndex(16);
    this.renderer = new CanvasRenderer(this.surface, config.initialStyle ?? 'formal');
    this.renderer.watermarkPolicy = config.watermarkPolicy ?? null;
    this.presenter = new PresentationController();
    this.undoManager = new PerUserUndoManager(this.clientId, this.actorId);

    this.renderer.syncSurfaceDimensions(this.camera);
  }

  // ── Lifecycle ──────────────────────────────────────────────────────────────

  public mount(): void {
    this.mounted = true;
    this.renderer.syncSurfaceDimensions(this.camera);
  }

  public adoptClientId(serverClientId: string): void {
    const trimmed = serverClientId.trim();
    if (!trimmed) return;
    this.clientId = trimmed;
    this.hlcClock.setNodeId(trimmed);
    this.undoManager.setSelfClientId(trimmed);
  }

  public resize(width: number, height: number, dpr: number): void {
    this.camera.width = Math.max(1, width);
    this.camera.height = Math.max(1, height);
    this.camera.dpr = dpr;
    this.camera.renderDpr = clampRenderDpr(dpr);
    this.renderer.syncSurfaceDimensions(this.camera);
    this.emitViewportChanged();
  }

  public destroy(): void {
    if (this.rafId !== null) {
      this.surface.cancelAnimationFrame(this.rafId);
      this.rafId = null;
    }
    this.mounted = false;
    this.spatial.clear();
    this.renderer.clearCaches();
    this.elements.clear();
    this.listeners.clear();
  }

  // ── Event Bus ──────────────────────────────────────────────────────────────

  public on<K extends keyof CanvasEngineEventMap>(
    event: K,
    handler: (payload: CanvasEngineEventMap[K]) => void,
  ): () => void {
    let set = this.listeners.get(event);
    if (!set) {
      set = new Set();
      this.listeners.set(event, set);
    }
    set.add(handler as (payload: unknown) => void);
    return () => {
      set?.delete(handler as (payload: unknown) => void);
    };
  }

  private emit<K extends keyof CanvasEngineEventMap>(event: K, payload: CanvasEngineEventMap[K]): void {
    const set = this.listeners.get(event);
    if (!set) return;
    for (const fn of set) {
      fn(payload);
    }
  }

  // ── Scene Loading, Sync & CRDT Rebase ──────────────────────────────────────

  public loadSceneDocument(doc: SceneDocument): { nodeCount: number; edgeSegCount: number } {
    this.crdtState = new LWWDocumentState(doc.docId, doc.title ?? 'Untitled');
    this.crdtState.renderStyle = doc.renderStyle;
    this.crdtState.theme = doc.theme ?? 'light';
    this.crdtState.seq = doc.seq ?? 0;
    this.crdtState.zEpoch = doc.zEpoch ?? 1;

    this.elements.clear();
    const hlc = this.hlcClock.tick();
    for (const el of Object.values(doc.elements)) {
      if (el.isDeleted) continue;
      const sanitized: SceneElement = {
        ...el,
        x: sanitizeCoord(el.x),
        y: sanitizeCoord(el.y),
        width: Math.max(0, sanitizeCoord(el.width)),
        height: Math.max(0, sanitizeCoord(el.height)),
        roughSeed: el.roughSeed > 0 ? el.roughSeed : fnv1a32(el.id),
      };
      this.elements.set(sanitized.id, sanitized);
      this.crdtState.applySetField(sanitized.id, sanitized.type, '__deleted__', false, hlc, this.actorId);
      this.crdtState.applySetField(sanitized.id, sanitized.type, 'x', sanitized.x, hlc, this.actorId);
      this.crdtState.applySetField(sanitized.id, sanitized.type, 'y', sanitized.y, hlc, this.actorId);
      this.crdtState.applySetField(sanitized.id, sanitized.type, 'width', sanitized.width, hlc, this.actorId);
      this.crdtState.applySetField(sanitized.id, sanitized.type, 'height', sanitized.height, hlc, this.actorId);
      this.crdtState.applySetField(sanitized.id, sanitized.type, 'zIndex', sanitized.zIndex || 'a0', hlc, this.actorId);
      if (sanitized.parentId) {
        this.crdtState.applySetField(sanitized.id, sanitized.type, 'parentId', sanitized.parentId, hlc, this.actorId);
      }
      if (sanitized.label?.text) {
        this.crdtState.applySetField(sanitized.id, sanitized.type, 'label.text', sanitized.label.text, hlc, this.actorId);
      }
    }

    this.renderer.renderStyle = doc.renderStyle;
    this.renderer.theme = doc.theme ?? 'light';
    const counts = this.spatial.bulkLoad(this.elements.values());
    this.renderer.markAllDirty();
    return counts;
  }

  public loadSnapshotBytes(
    bytes: Uint8Array,
    pendingOps: readonly PendingOpRecord[] = [],
    reason: 'init' | 'resync' | 'rollback' = 'init',
  ): RebaseResult {
    const decoded = decodeSnapshotPayload(bytes);
    const effectiveReason = decoded.isRollback ? 'rollback' : reason;
    return this.loadDecodedSnapshot(decoded, pendingOps, effectiveReason);
  }

  public loadDecodedSnapshot(
    decoded: DecodedSnapshot,
    pendingOps: readonly PendingOpRecord[] = [],
    reason: 'init' | 'resync' | 'rollback' = 'init',
  ): RebaseResult {
    const effectiveReason = decoded.isRollback ? 'rollback' : reason;
    const res = rebasePendingOpsOnSnapshot(decoded, pendingOps, effectiveReason, this.undoManager, this.hlcClock);
    this.crdtState = res.state;
    this.rebuildProjectionAndSpatial();
    if (effectiveReason === 'rollback') {
      this.emitHistoryChanged();
    }
    return res;
  }

  public rebuildProjectionAndSpatial(): void {
    const projected = this.crdtState.projectSceneDocument();
    this.elements.clear();
    for (const [id, el] of Object.entries(projected.elements)) {
      this.elements.set(id, el);
    }
    this.spatial.bulkLoad(this.elements.values());
    this.renderer.markStaticDirty();
  }

  public applyLocalMutations(
    mutations: Mutation[],
    label: string,
    opKind: OpKind = 'mutation',
    coalesceKey?: string,
  ): { tx: UndoTransaction; chunks: ChunkedOpBatch[] } {
    if (this.readOnly) {
      this.emit('web.engine.error_occurred', {
        code: 'DFG_WEB_READONLY_DENIED',
        reason: 'viewer_cannot_mutate',
        message: 'Read-only mode prohibits mutations',
        recoverable: true,
      });
      throw new Error('DFG_WEB_READONLY_DENIED: viewer_cannot_mutate');
    }
    if (this.presenter.active) {
      this.emit('web.engine.error_occurred', {
        code: 'DFG_WEB_INVALID_STATE',
        reason: 'mutation_blocked_in_presentation',
        message: 'Cannot mutate canvas during presentation mode',
        recoverable: true,
      });
      throw new Error('DFG_WEB_INVALID_STATE: mutation_blocked_in_presentation');
    }

    // Check max elements limit on upserts
    let newUpserts = 0;
    for (const m of mutations) {
      if (m.kind === 'upsert_element' && !this.elements.has(m.elementId)) {
        newUpserts++;
      }
    }
    if (this.elements.size + newUpserts > this.maxElementsPerDoc) {
      this.emit('web.engine.error_occurred', {
        code: 'DFG_WEB_ELEMENT_LIMIT_EXCEEDED',
        reason: 'canvas_over_max_elements',
        message: `Element count exceeds maxElementsPerDoc (${this.maxElementsPerDoc})`,
        recoverable: true,
      });
      throw new Error('DFG_WEB_ELEMENT_LIMIT_EXCEEDED: canvas_over_max_elements');
    }

    const txId = nextTxId();
    const nowMs = Date.now();
    const chunks = enqueueMutationsWithChunking(mutations, {
      tenantId: this.tenantId,
      docId: this.docId,
      clientId: this.clientId,
      baseSeq: this.crdtState.seq,
      txId,
      opKind,
      hlcClock: this.hlcClock,
      nowMs,
    });

    const allDeltas = [];
    for (const ch of chunks) {
      const chMutations = ch.frame.payload.mutations;
      const chHlc = ch.frame.payload.hlc;
      const deltas = snapshotBeforeDeltas(this.crdtState, chMutations, chHlc, ch.record.clientOpId);
      allDeltas.push(...deltas);
      this.crdtState.applyMutations(chMutations, chHlc, this.actorId);
      this.undoManager.bindClientOpToTx(ch.record.clientOpId, txId);
    }

    const tx: UndoTransaction = {
      txId,
      actorId: this.actorId,
      txOwnerUserId: this.actorId,
      opKind,
      label,
      deltas: allDeltas,
      coalesceKey,
      createdAt: nowMs,
    };
    this.undoManager.recordLocalTransaction(tx);

    this.rebuildProjectionAndSpatial();
    this.emit('web.op.committed', {
      txId,
      opKind,
      label,
      hlc: chunks[chunks.length - 1]?.frame.payload.hlc ?? this.hlcClock.currentString(),
      mutations,
      chunks,
    });
    this.emitHistoryChanged();
    return { tx, chunks };
  }

  public applyRemoteOpBatch(batch: Parameters<PerUserUndoManager['onRemoteOpBatch']>[0]): void {
    this.undoManager.onRemoteOpBatch(batch, this.crdtState, this.hlcClock);
    this.rebuildProjectionAndSpatial();
    this.emitHistoryChanged();
  }

  public handleOpAck(ack: OpAckPayload, explicitTxId?: string): void {
    this.undoManager.handleOpAck(ack, this.crdtState, explicitTxId);
    if (ack.accepted) {
      if (ack.effectiveHlc) {
        this.hlcClock.receive(ack.effectiveHlc);
      }
      if (ack.committedSeq > this.crdtState.seq) {
        this.crdtState.seq = ack.committedSeq;
      }
    }
  }

  public undo(): UndoExecutionResult {
    if (this.readOnly) {
      throw new Error('DFG_WEB_READONLY_DENIED: viewer_cannot_mutate');
    }
    const res = this.undoManager.undo(this.crdtState, this.hlcClock);
    if (res.status === 'applied') {
      const txId = res.txId || nextTxId();
      const chunks = enqueueMutationsWithChunking(res.mutations, {
        tenantId: this.tenantId,
        docId: this.docId,
        clientId: this.clientId,
        baseSeq: this.crdtState.seq,
        txId,
        opKind: 'undo',
        hlcClock: this.hlcClock,
        initialHlc: res.hlc,
      });
      const redoTop = this.undoManager.redoStack[this.undoManager.redoStack.length - 1];
      for (let ci = 0; ci < chunks.length; ci++) {
        const ch = chunks[ci];
        if (redoTop) {
          this.undoManager.bindClientOpToTx(ch.record.clientOpId, redoTop.txId);
          if (ci > 0) {
            this.crdtState.applyMutations(ch.frame.payload.mutations, ch.frame.payload.hlc, this.actorId);
            for (const m of ch.frame.payload.mutations) {
              for (const d of redoTop.deltas) {
                if (d.elementId === m.elementId && (d.fieldPath === '__deleted__' || (m.fields && d.fieldPath in m.fields))) {
                  d.afterHLC = ch.frame.payload.hlc;
                  d.clientOpId = ch.record.clientOpId;
                }
              }
            }
          } else {
            for (const d of redoTop.deltas) {
              if (d.clientOpId === undefined) d.clientOpId = ch.record.clientOpId;
            }
          }
        }
      }
      this.rebuildProjectionAndSpatial();
      this.emit('web.op.committed', {
        txId,
        opKind: 'undo',
        label: '撤销',
        hlc: chunks[chunks.length - 1]?.frame.payload.hlc ?? res.hlc ?? this.hlcClock.currentString(),
        mutations: res.mutations,
        chunks,
      });
      this.emitHistoryChanged();
    }
    return res;
  }

  public redo(): UndoExecutionResult {
    if (this.readOnly) {
      throw new Error('DFG_WEB_READONLY_DENIED: viewer_cannot_mutate');
    }
    const res = this.undoManager.redo(this.crdtState, this.hlcClock);
    if (res.status === 'applied') {
      const txId = res.txId || nextTxId();
      const chunks = enqueueMutationsWithChunking(res.mutations, {
        tenantId: this.tenantId,
        docId: this.docId,
        clientId: this.clientId,
        baseSeq: this.crdtState.seq,
        txId,
        opKind: 'redo',
        hlcClock: this.hlcClock,
        initialHlc: res.hlc,
      });
      const undoTop = this.undoManager.undoStack[this.undoManager.undoStack.length - 1];
      for (let ci = 0; ci < chunks.length; ci++) {
        const ch = chunks[ci];
        if (undoTop) {
          this.undoManager.bindClientOpToTx(ch.record.clientOpId, undoTop.txId);
          if (ci > 0) {
            this.crdtState.applyMutations(ch.frame.payload.mutations, ch.frame.payload.hlc, this.actorId);
            for (const m of ch.frame.payload.mutations) {
              for (const d of undoTop.deltas) {
                if (d.elementId === m.elementId && (d.fieldPath === '__deleted__' || (m.fields && d.fieldPath in m.fields))) {
                  d.afterHLC = ch.frame.payload.hlc;
                  d.clientOpId = ch.record.clientOpId;
                }
              }
            }
          } else {
            for (const d of undoTop.deltas) {
              if (d.clientOpId === undefined) d.clientOpId = ch.record.clientOpId;
            }
          }
        }
      }
      this.rebuildProjectionAndSpatial();
      this.emit('web.op.committed', {
        txId,
        opKind: 'redo',
        label: '重做',
        hlc: chunks[chunks.length - 1]?.frame.payload.hlc ?? res.hlc ?? this.hlcClock.currentString(),
        mutations: res.mutations,
        chunks,
      });
      this.emitHistoryChanged();
    }
    return res;
  }

  public updateRemotePresence(clientId: string, presence: PresenceUpdatePayload | null): void {
    if (!presence || presence.kind === 'leave') {
      this.renderer.peerCursors.delete(clientId);
      this.renderer.markDynamicDirty();
      return;
    }
    const prev = this.renderer.peerCursors.get(clientId) ?? {
      clientId,
      displayName: presence.displayName ?? clientId,
      color: presence.color ?? '#2563EB',
      x: 0,
      y: 0,
      hasCursor: false,
    };
    if (presence.displayName) {
      prev.displayName = presence.displayName;
    }
    if (presence.color) {
      prev.color = presence.color;
    }
    if (presence.cursor) {
      prev.x = presence.cursor.x;
      prev.y = presence.cursor.y;
      prev.hasCursor = true;
    }
    const nextSelection = presence.selectionIds ?? presence.selection;
    if (Array.isArray(nextSelection)) {
      prev.selectionIds = [...nextSelection];
    }
    if (
      presence.viewport &&
      Number.isFinite(presence.viewport.x) &&
      Number.isFinite(presence.viewport.y) &&
      Number.isFinite(presence.viewport.zoom)
    ) {
      prev.viewport = {
        x: presence.viewport.x,
        y: presence.viewport.y,
        zoom: presence.viewport.zoom,
      };
    }
    if (presence.kind === 'text_lock_release') {
      prev.textLockElementId = undefined;
    } else if (presence.kind === 'text_lock_acquire' || presence.kind === 'text_lock_renew') {
      if (presence.textLock?.elementId) {
        prev.textLockElementId = presence.textLock.elementId;
      }
    } else if (presence.textLock !== undefined) {
      prev.textLockElementId = presence.textLock.elementId || undefined;
    }
    if (presence.laserTrail) {
      prev.laserTrail = presence.laserTrail;
    }
    this.renderer.peerCursors.set(clientId, prev);
    this.renderer.markDynamicDirty();
  }

  // ── Rendering, Style, Camera & Watermark ───────────────────────────────────

  public setRenderStyle(style: RenderStyle): number {
    const prev = this.renderer.renderStyle;
    const switchMs = this.renderer.setRenderStyle(style);
    this.crdtState.renderStyle = style;
    if (prev !== style) {
      this.emit('web.render.style_changed', { prevStyle: prev, nextStyle: style, switchMs });
    }
    return switchMs;
  }

  public getRenderStyle(): RenderStyle {
    return this.renderer.renderStyle;
  }

  public setWatermarkPolicy(policy: WatermarkRenderPolicy | null): void {
    this.renderer.watermarkPolicy = policy;
    this.renderer.markStaticDirty();
  }

  public setMaxElementsLimit(limit: number): void {
    this.maxElementsPerDoc = Math.max(1, Math.floor(limit));
  }

  public setTool(tool: ToolMode): void {
    this.activeTool = tool;
  }

  public panBy(dxScreen: number, dyScreen: number): void {
    this.camera.x += dxScreen;
    this.camera.y += dyScreen;
    this.renderer.markAllDirty();
    this.emitViewportChanged();
  }

  public zoomAt(screenX: number, screenY: number, factor: number): void {
    const worldBefore = this.screenToWorld(screenX, screenY);
    const nextZoom = clamp(this.camera.zoom * factor, 0.05, 8.0);
    this.camera.zoom = nextZoom;
    this.camera.x = screenX - worldBefore.x * nextZoom;
    this.camera.y = screenY - worldBefore.y * nextZoom;
    this.renderer.markAllDirty();
    this.emitViewportChanged();
  }

  public setCamera(x: number, y: number, zoom: number): void {
    this.camera.x = x;
    this.camera.y = y;
    this.camera.zoom = clamp(zoom, 0.05, 8.0);
    this.renderer.markAllDirty();
    this.emitViewportChanged();
  }

  public screenToWorld(sx: number, sy: number): Point {
    return {
      x: (sx - this.camera.x) / this.camera.zoom,
      y: (sy - this.camera.y) / this.camera.zoom,
    };
  }

  public worldToScreen(wx: number, wy: number): Point {
    return {
      x: wx * this.camera.zoom + this.camera.x,
      y: wy * this.camera.zoom + this.camera.y,
    };
  }

  public renderNow(nowTs = performance.now(), budgetOverrideMs?: number) {
    return this.renderer.renderFrame(
      this.camera,
      this.elements,
      this.spatial,
      this.presenter,
      nowTs,
      budgetOverrideMs,
    );
  }

  // ── Hit-Testing, Selection, Text Layout & Routing Facades ──────────────────

  public hitTestWorld(wx: number, wy: number): HitResult | null {
    return this.spatial.hitTest(wx, wy, this.camera.zoom, this.elements, this.renderer.selectedIds);
  }

  public hitTestScreen(sx: number, sy: number): HitResult | null {
    const w = this.screenToWorld(sx, sy);
    return this.hitTestWorld(w.x, w.y);
  }

  public selectElements(ids: string[], additive = false): void {
    if (!additive) this.renderer.selectedIds.clear();
    for (const id of ids) {
      if (this.elements.has(id)) this.renderer.selectedIds.add(id);
    }
    this.renderer.markDynamicDirty();
    this.emit('web.selection.changed', { selectedIds: Array.from(this.renderer.selectedIds) });
  }

  public commitTextEdit(elementId: string, finalText: string): ComputedTextLayout | null {
    const el = this.elements.get(elementId);
    if (!el) return null;
    const pad = el.label?.padding ?? 8;
    const pads = resolveLabelPadding(el);
    const layout = computeTextLayout(
      finalText,
      {
        fontFamily: el.label?.fontFamily || 'Inter, Noto Sans SC, sans-serif',
        fontWeight: el.label?.fontWeight ?? 500,
        fontStyle: el.label?.fontStyle,
        fontSize: el.label?.fontSize ?? 14,
        lineHeight: el.label?.lineHeight ?? 1.4,
        textAlign: el.label?.textAlign ?? 'center',
        verticalAlign: el.label?.verticalAlign ?? 'middle',
        renderStyle: this.renderer.renderStyle,
      },
      Math.max(1, el.width - pads.left - pads.right),
      Math.max(1, el.height - pads.top - pads.bottom),
      pad,
      this.surface.measureCanvasContext(),
    );
    this.applyLocalMutations(
      [
        {
          kind: 'set_fields',
          elementId,
          fields: {
            'label.text': finalText.replace(/\r\n/g, '\n').slice(0, 16384),
            computedTextLayout: layout,
          },
        },
      ],
      '编辑文本',
    );
    this.renderer.editingTextElementId = null;
    return layout;
  }

  public routeEdge(edgeId: string, opts?: { resetPorts?: boolean }) {
    const edge = this.elements.get(edgeId);
    if (!edge || edge.type !== 'edge') return null;
    const srcId = String(edge.props['sourceId'] ?? '');
    const dstId = String(edge.props['targetId'] ?? '');
    const src = this.elements.get(srcId);
    const dst = this.elements.get(dstId);
    if (!src || !dst) return null;

    const obstacles = [];
    for (const el of this.elements.values()) {
      if (el.isDeleted || el.type === 'edge' || el.type === 'freehand' || el.props?.['hiddenByCollapse'] === true) continue;
      obstacles.push(
        rectToObstacleBox({
          id: el.id,
          x: el.x,
          y: el.y,
          width: el.width,
          height: el.height,
          angle: el.angle,
          isContainer: el.type === 'group' || el.type === 'swimlane' || el.type === 'frame',
          collapsed: Boolean(el.collapsed || el.props['collapsed']),
        }),
      );
    }

    const pad = QUERY_BBOX_RETRY_PADDING;
    const expandedBBox = {
      minX: Math.min(src.x, dst.x) - pad,
      minY: Math.min(src.y, dst.y) - pad,
      maxX: Math.max(src.x + src.width, dst.x + dst.width) + pad,
      maxY: Math.max(src.y + src.height, dst.y + dst.height) + pad,
    };
    const existingSegments = this.spatial.edgeSegRBush
      .search(expandedBBox)
      .filter((seg) => {
        if (seg.edgeId === edgeId) return false;
        const other = this.elements.get(seg.edgeId);
        return Boolean(other && !other.isDeleted);
      })
      .map((seg) => ({
        edgeId: seg.edgeId,
        x1: seg.x1,
        y1: seg.y1,
        x2: seg.x2,
        y2: seg.y2,
      }));

    const srcPort = opts?.resetPorts
      ? undefined
      : (edge.props['sourcePort'] as import('./types.ts').PortAnchor | undefined);
    const dstPort = opts?.resetPorts
      ? undefined
      : (edge.props['targetPort'] as import('./types.ts').PortAnchor | undefined);
    const res = routeSingleEdgeOrthogonal({
      srcRect: { id: src.id, x: src.x, y: src.y, width: src.width, height: src.height, angle: src.angle },
      dstRect: { id: dst.id, x: dst.x, y: dst.y, width: dst.width, height: dst.height, angle: dst.angle },
      srcPort,
      dstPort,
      obstacles,
      existingSegments,
    });
    return { ...res, edgeId };
  }

  public dragEdgeSegment(edgeId: string, segIndex: number, newCoord: number): void {
    const edge = this.elements.get(edgeId);
    if (!edge || edge.type !== 'edge') return;
    const poly = getEdgePolyline(edge);
    const updated = applyManualSegmentDrag(
      poly,
      segIndex,
      newCoord,
      Array.isArray(edge.props['pinnedSegments']) ? (edge.props['pinnedSegments'] as never[]) : [],
    );
    this.applyLocalMutations(
      [
        {
          kind: 'set_fields',
          elementId: edgeId,
          fields: {
            'props.routeMode': updated.routeMode,
            'props.sourcePoint': updated.sourcePoint,
            'props.targetPoint': updated.targetPoint,
            'props.waypoints': updated.waypoints,
            'props.pinnedSegments': updated.pinnedSegments,
          },
        },
      ],
      '微调正交折线',
    );
  }

  public runAutoLayout(direction: LayoutDirection = 'TB'): void {
    const allElements: SceneElement[] = [];
    const allEdges: LayoutEdge[] = [];
    const elMap = new Map<string, SceneElement>();

    for (const el of this.elements.values()) {
      if (el.isDeleted || el.props?.['hiddenByCollapse'] === true) continue;
      elMap.set(el.id, el);
      if (el.type === 'edge') {
        allEdges.push({
          id: el.id,
          sourceId: String(el.props['sourceId'] ?? ''),
          targetId: String(el.props['targetId'] ?? ''),
        });
      } else {
        allElements.push(el);
      }
    }

    const frames = allElements
      .filter((e) => e.type === 'frame')
      .sort((a, b) => {
        const ao = Number(a.props?.['frameOrder'] ?? Number.MAX_SAFE_INTEGER);
        const bo = Number(b.props?.['frameOrder'] ?? Number.MAX_SAFE_INTEGER);
        if (ao !== bo) return ao - bo;
        return a.x - b.x || a.y - b.y || (a.id < b.id ? -1 : 1);
      });
    const nonFrameElements = allElements.filter((e) => e.type !== 'frame');

    const containsCenter = (container: SceneElement, child: SceneElement): boolean => {
      const cx = child.x + child.width / 2;
      const cy = child.y + child.height / 2;
      return (
        cx >= container.x &&
        cx <= container.x + container.width &&
        cy >= container.y &&
        cy <= container.y + container.height
      );
    };

    const resolveOwningFrameId = (el: SceneElement): string | null => {
      if (el.type === 'frame') return el.id;
      let curId = el.parentId;
      for (let hop = 0; hop < 8 && curId; hop++) {
        const parent = elMap.get(curId);
        if (!parent) break;
        if (parent.type === 'frame') return parent.id;
        curId = parent.parentId;
      }
      let bestFrame: SceneElement | null = null;
      let bestArea = Infinity;
      for (const f of frames) {
        if (containsCenter(f, el)) {
          const area = Math.max(1, f.width * f.height);
          if (area < bestArea) {
            bestArea = area;
            bestFrame = f;
          }
        }
      }
      return bestFrame ? bestFrame.id : null;
    };

    const resolveImmediateGroupId = (
      el: SceneElement,
      allowedGroups: ReadonlyMap<string, SceneElement>,
    ): string | null => {
      let curId = el.parentId;
      for (let hop = 0; hop < 8 && curId; hop++) {
        if (curId === el.id) break;
        const parent = elMap.get(curId);
        if (!parent) break;
        if (allowedGroups.has(parent.id)) return parent.id;
        if (parent.type === 'frame') break;
        curId = parent.parentId;
      }
      let bestGroup: SceneElement | null = null;
      let bestArea = Infinity;
      for (const g of allowedGroups.values()) {
        if (g.id === el.id) continue;
        if (containsCenter(g, el)) {
          const area = Math.max(1, g.width * g.height);
          if (area < bestArea) {
            bestArea = area;
            bestGroup = g;
          }
        }
      }
      return bestGroup ? bestGroup.id : null;
    };

    interface ScopePlacement {
      x: number;
      y: number;
      width?: number;
      height?: number;
    }

    interface ScopeLayoutOutput {
      placements: Map<string, ScopePlacement>;
      width: number;
      height: number;
    }

    /**
     * Hierarchical Group-aware Sugiyama layout inside a single scope (a Frame, a Group, or the unframed canvas).
     * Lays out children inside each Group first, sizes each Group tightly around its children,
     * then lays out Groups + ungrouped sibling nodes together with lifted edges so zero nodes escape their Group.
     */
    const layoutScope = (
      scopeEls: SceneElement[],
      nodeSep: number,
      rankSep: number,
      depth = 0,
    ): ScopeLayoutOutput => {
      const placements = new Map<string, ScopePlacement>();
      if (scopeEls.length === 0) {
        return { placements, width: 0, height: 0 };
      }

      const scopeGroupMap = new Map<string, SceneElement>();
      for (const el of scopeEls) {
        if (el.type === 'group') scopeGroupMap.set(el.id, el);
      }

      // Partition elements by their immediate enclosing Group inside this scope
      const childrenByGroup = new Map<string, SceneElement[]>();
      for (const gid of scopeGroupMap.keys()) childrenByGroup.set(gid, []);

      const topLevelGroups: SceneElement[] = [];
      const topLevelLeaves: SceneElement[] = [];
      const ownerOfElement = new Map<string, string>(); // maps any descendant id -> its top-level block id

      for (const el of scopeEls) {
        const gid = resolveImmediateGroupId(el, scopeGroupMap);
        if (gid && childrenByGroup.has(gid)) {
          childrenByGroup.get(gid)!.push(el);
        } else if (el.type === 'group') {
          topLevelGroups.push(el);
        } else if (el.type !== 'swimlane' && el.type !== 'frame') {
          topLevelLeaves.push(el);
        }
      }

      // Recursively collect all descendants of a top-level group
      const collectDescendants = (gid: string, out: SceneElement[], visited: Set<string>): void => {
        const direct = childrenByGroup.get(gid) ?? [];
        for (const child of direct) {
          if (visited.has(child.id)) continue;
          visited.add(child.id);
          out.push(child);
          if (child.type === 'group') {
            collectDescendants(child.id, out, visited);
          }
        }
      };

      const groupChildResults = new Map<
        string,
        {
          newW: number;
          newH: number;
          padX: number;
          padTop: number;
          childLayout: ScopeLayoutOutput;
        }
      >();

      for (const grp of topLevelGroups) {
        ownerOfElement.set(grp.id, grp.id);
        const descendants: SceneElement[] = [];
        collectDescendants(grp.id, descendants, new Set([grp.id]));
        for (const d of descendants) {
          ownerOfElement.set(d.id, grp.id);
        }

        const headerH = Math.max(30, Number(grp.props?.['headerHeight'] ?? 32));
        const padX = 24;
        const padTop = headerH + 14;
        const padBottom = 22;

        if (descendants.length > 0 && depth < 3) {
          const inner = layoutScope(
            descendants,
            Math.max(24, Math.round(nodeSep * 0.72)),
            Math.max(40, Math.round(rankSep * 0.72)),
            depth + 1,
          );
          const minW = Math.max(160, Math.min(grp.width, 220));
          const minH = Math.max(110, Math.min(grp.height, 140));
          const newW = q2(Math.max(minW, inner.width + padX * 2));
          const newH = q2(Math.max(minH, inner.height + padTop + padBottom));
          groupChildResults.set(grp.id, { newW, newH, padX, padTop, childLayout: inner });
        } else {
          groupChildResults.set(grp.id, {
            newW: q2(grp.width),
            newH: q2(grp.height),
            padX,
            padTop,
            childLayout: { placements: new Map(), width: 0, height: 0 },
          });
        }
      }

      for (const leaf of topLevelLeaves) {
        ownerOfElement.set(leaf.id, leaf.id);
      }

      // Build top-level synthetic nodes (treat groups as 'shape' blocks so sugiyamaLayout positions them!)
      const topNodes: LayoutNode[] = [];
      const topBlockIds = new Set<string>();

      for (const grp of topLevelGroups) {
        const info = groupChildResults.get(grp.id)!;
        topBlockIds.add(grp.id);
        topNodes.push({
          id: grp.id,
          kind: 'shape',
          x: grp.x,
          y: grp.y,
          width: grp.locked ? grp.width : info.newW,
          height: grp.locked ? grp.height : info.newH,
          angle: grp.angle,
          locked: grp.locked,
        });
      }

      for (const leaf of topLevelLeaves) {
        topBlockIds.add(leaf.id);
        topNodes.push({
          id: leaf.id,
          kind: leaf.type,
          x: leaf.x,
          y: leaf.y,
          width: leaf.width,
          height: leaf.height,
          angle: leaf.angle,
          locked: leaf.locked,
          collapsed: leaf.collapsed,
        });
      }

      if (topNodes.length === 0) {
        return { placements, width: 0, height: 0 };
      }

      // Lift all edges between descendants up to their owning top-level blocks
      const liftedEdgeSeen = new Set<string>();
      const liftedEdges: LayoutEdge[] = [];
      for (const e of allEdges) {
        const u = ownerOfElement.get(e.sourceId);
        const v = ownerOfElement.get(e.targetId);
        if (!u || !v || u === v || !topBlockIds.has(u) || !topBlockIds.has(v)) continue;
        const key = `${u}->${v}`;
        if (liftedEdgeSeen.has(key)) continue;
        liftedEdgeSeen.add(key);
        liftedEdges.push({ id: `${e.id}__${key}`, sourceId: u, targetId: v });
      }

      const res = sugiyamaLayout(topNodes, liftedEdges, { direction, nodeSep, rankSep });

      // Normalize bounding box to (0, 0)
      let minX = Infinity;
      let minY = Infinity;
      let maxX = -Infinity;
      let maxY = -Infinity;
      for (const pos of res.positions.values()) {
        if (pos.x < minX) minX = pos.x;
        if (pos.y < minY) minY = pos.y;
        if (pos.x + pos.width > maxX) maxX = pos.x + pos.width;
        if (pos.y + pos.height > maxY) maxY = pos.y + pos.height;
      }
      if (!Number.isFinite(minX)) {
        return { placements, width: 0, height: 0 };
      }

      for (const [id, pos] of res.positions.entries()) {
        const nx = q2(pos.x - minX);
        const ny = q2(pos.y - minY);
        const grpInfo = groupChildResults.get(id);
        if (grpInfo) {
          const grpEl = scopeGroupMap.get(id)!;
          const gw = grpEl.locked ? q2(grpEl.width) : grpInfo.newW;
          const gh = grpEl.locked ? q2(grpEl.height) : grpInfo.newH;
          if (!grpEl.locked) {
            placements.set(id, { x: nx, y: ny, width: gw, height: gh });
          }
          const innerW = grpInfo.childLayout.width;
          const innerH = grpInfo.childLayout.height;
          const extraX = Math.max(0, (gw - grpInfo.padX * 2 - innerW) / 2);
          const innerBaseX = q2(nx + grpInfo.padX + extraX);
          const innerBaseY = q2(ny + grpInfo.padTop + Math.max(0, (gh - grpInfo.padTop - 22 - innerH) / 2));
          for (const [cid, cpos] of grpInfo.childLayout.placements.entries()) {
            const cEl = elMap.get(cid);
            if (cEl?.locked) continue;
            placements.set(cid, {
              x: q2(innerBaseX + cpos.x),
              y: q2(innerBaseY + cpos.y),
              ...(cpos.width !== undefined ? { width: cpos.width } : {}),
              ...(cpos.height !== undefined ? { height: cpos.height } : {}),
            });
          }
        } else {
          const el = elMap.get(id);
          if (!el?.locked) {
            placements.set(id, { x: nx, y: ny });
          }
        }
      }

      return {
        placements,
        width: q2(Math.max(0, maxX - minX)),
        height: q2(Math.max(0, maxY - minY)),
      };
    };

    const mutations: Mutation[] = [];
    const emitPlacementMutations = (
      placements: Map<string, ScopePlacement>,
      offsetX: number,
      offsetY: number,
    ): void => {
      for (const [id, p] of placements.entries()) {
        const fields: Record<string, unknown> = {
          x: q2(offsetX + p.x),
          y: q2(offsetY + p.y),
        };
        if (p.width !== undefined) fields['width'] = q2(p.width);
        if (p.height !== undefined) fields['height'] = q2(p.height);
        mutations.push({ kind: 'set_fields', elementId: id, fields });
      }
    };

    // ── Mode 1: Selection-Scoped Layout ──────────────────────────────────────
    const selectedEls = Array.from(this.renderer.selectedIds)
      .map((id) => elMap.get(id))
      .filter((e): e is SceneElement => Boolean(e && e.type !== 'edge'));

    if (selectedEls.length === 1 && selectedEls[0].type === 'frame') {
      const frame = selectedEls[0];
      const frameMembers = nonFrameElements.filter((el) => resolveOwningFrameId(el) === frame.id);
      if (frameMembers.length > 0) {
        const layout = layoutScope(frameMembers, 34, 54);
        const frameHeaderH = 44;
        const framePadX = 32;
        const framePadBottom = 32;
        const nextW = frame.locked ? frame.width : q2(Math.max(frame.width, layout.width + framePadX * 2));
        const nextH = frame.locked
          ? frame.height
          : q2(Math.max(frame.height, layout.height + frameHeaderH + framePadBottom));
        if (!frame.locked && (nextW !== frame.width || nextH !== frame.height)) {
          mutations.push({
            kind: 'set_fields',
            elementId: frame.id,
            fields: { width: nextW, height: nextH },
          });
        }
        const offsetX = q2(frame.x + framePadX + Math.max(0, (nextW - framePadX * 2 - layout.width) / 2));
        const offsetY = q2(
          frame.y + frameHeaderH + Math.max(0, (nextH - frameHeaderH - framePadBottom - layout.height) / 2),
        );
        emitPlacementMutations(layout.placements, offsetX, offsetY);
      }
      if (mutations.length > 0) {
        this.applyLocalMutations(mutations, '自动分层布局', 'layout_batch');
      }
      return;
    }

    if (selectedEls.length === 1 && selectedEls[0].type === 'group') {
      const grp = selectedEls[0];
      const allowed = new Map<string, SceneElement>([[grp.id, grp]]);
      const directAndNested = nonFrameElements.filter((el) => {
        if (el.id === grp.id) return false;
        return resolveImmediateGroupId(el, allowed) === grp.id;
      });
      if (directAndNested.length > 0) {
        const layout = layoutScope(directAndNested, 28, 46);
        const headerH = Math.max(30, Number(grp.props?.['headerHeight'] ?? 32));
        const padX = 24;
        const padTop = headerH + 14;
        const padBottom = 22;
        const nextW = grp.locked ? grp.width : q2(Math.max(160, layout.width + padX * 2));
        const nextH = grp.locked ? grp.height : q2(Math.max(110, layout.height + padTop + padBottom));
        if (!grp.locked && (nextW !== grp.width || nextH !== grp.height)) {
          mutations.push({
            kind: 'set_fields',
            elementId: grp.id,
            fields: { width: nextW, height: nextH },
          });
        }
        const offsetX = q2(grp.x + padX + Math.max(0, (nextW - padX * 2 - layout.width) / 2));
        const offsetY = q2(grp.y + padTop + Math.max(0, (nextH - padTop - padBottom - layout.height) / 2));
        emitPlacementMutations(layout.placements, offsetX, offsetY);
      }
      if (mutations.length > 0) {
        this.applyLocalMutations(mutations, '自动分层布局', 'layout_batch');
      }
      return;
    }

    const selectedMovableLeaves = selectedEls.filter(
      (e) => e.type !== 'frame' && e.type !== 'group' && e.type !== 'swimlane',
    );
    if (selectedEls.length >= 2 && selectedMovableLeaves.length >= 2) {
      const origMinX = Math.min(...selectedMovableLeaves.map((e) => e.x));
      const origMinY = Math.min(...selectedMovableLeaves.map((e) => e.y));
      const layout = layoutScope(selectedMovableLeaves, 36, 56);
      emitPlacementMutations(layout.placements, origMinX, origMinY);
      if (mutations.length > 0) {
        this.applyLocalMutations(mutations, '自动分层布局', 'layout_batch');
      }
      return;
    }

    // ── Mode 2: Multi-Frame Partitioned Layout ───────────────────────────────
    if (frames.length > 0) {
      const membersByFrame = new Map<string, SceneElement[]>();
      for (const f of frames) membersByFrame.set(f.id, []);
      const unframedOrphans: SceneElement[] = [];

      for (const el of nonFrameElements) {
        const fid = resolveOwningFrameId(el);
        if (fid && membersByFrame.has(fid)) {
          membersByFrame.get(fid)!.push(el);
        } else {
          unframedOrphans.push(el);
        }
      }

      const placedFrames: Array<{ x: number; y: number; width: number; height: number }> = [];
      const FRAME_GAP = 64;

      for (const frame of frames) {
        const members = membersByFrame.get(frame.id) ?? [];
        let fx = q2(frame.x);
        let fy = q2(frame.y);
        let fw = q2(frame.width);
        let fh = q2(frame.height);

        // Avoid overlapping any earlier frame that expanded during layout
        if (!frame.locked) {
          for (const prev of placedFrames) {
            const vOverlap = Math.min(fy + fh, prev.y + prev.height) - Math.max(fy, prev.y);
            const hOverlap = Math.min(fx + fw, prev.x + prev.width) - Math.max(fx, prev.x);
            if (vOverlap > Math.min(fh, prev.height) * 0.35 && fx < prev.x + prev.width + FRAME_GAP) {
              fx = q2(prev.x + prev.width + FRAME_GAP);
            } else if (
              hOverlap > Math.min(fw, prev.width) * 0.35 &&
              fy < prev.y + prev.height + FRAME_GAP
            ) {
              fy = q2(prev.y + prev.height + FRAME_GAP);
            }
          }
        }

        if (members.length === 0) {
          if (!frame.locked && (fx !== frame.x || fy !== frame.y)) {
            mutations.push({ kind: 'set_fields', elementId: frame.id, fields: { x: fx, y: fy } });
          }
          placedFrames.push({ x: fx, y: fy, width: fw, height: fh });
          continue;
        }

        const layout = layoutScope(members, 34, 54);
        const frameHeaderH = 44;
        const framePadX = 32;
        const framePadBottom = 32;

        if (!frame.locked) {
          fw = q2(Math.max(fw, layout.width + framePadX * 2));
          fh = q2(Math.max(fh, layout.height + frameHeaderH + framePadBottom));
          if (fx !== frame.x || fy !== frame.y || fw !== frame.width || fh !== frame.height) {
            mutations.push({
              kind: 'set_fields',
              elementId: frame.id,
              fields: { x: fx, y: fy, width: fw, height: fh },
            });
          }
        }

        const offsetX = q2(fx + framePadX + Math.max(0, (fw - framePadX * 2 - layout.width) / 2));
        const offsetY = q2(
          fy + frameHeaderH + Math.max(0, (fh - frameHeaderH - framePadBottom - layout.height) / 2),
        );
        emitPlacementMutations(layout.placements, offsetX, offsetY);
        placedFrames.push({ x: fx, y: fy, width: fw, height: fh });
      }

      // Lay out any unframed orphan nodes separately at their own original origin (never dumped into Frame 1)
      if (unframedOrphans.length > 0) {
        const origMinX = Math.min(...unframedOrphans.map((e) => e.x));
        const origMinY = Math.min(...unframedOrphans.map((e) => e.y));
        const orphanLayout = layoutScope(unframedOrphans, 40, 64);
        emitPlacementMutations(orphanLayout.placements, origMinX, origMinY);
      }

      if (mutations.length > 0) {
        this.applyLocalMutations(mutations, '自动分层布局', 'layout_batch');
      }
      return;
    }

    // ── Mode 3: Single-Canvas Unframed Diagram (Group-Aware, Origin-Anchored) ─
    if (nonFrameElements.length === 0) return;
    const origMinX = Math.min(...nonFrameElements.map((e) => e.x));
    const origMinY = Math.min(...nonFrameElements.map((e) => e.y));
    const layout = layoutScope(nonFrameElements, 44, 72);
    emitPlacementMutations(layout.placements, origMinX, origMinY);
    if (mutations.length > 0) {
      this.applyLocalMutations(mutations, '自动分层布局', 'layout_batch');
    }
  }

  public runTidySubtree(rootNodeId: string, direction: SubtreeDirection = 'right') {
    const nodes: LayoutNode[] = [];
    const edges: LayoutEdge[] = [];
    for (const el of this.elements.values()) {
      if (el.isDeleted) continue;
      if (el.type === 'edge') {
        edges.push({
          id: el.id,
          sourceId: String(el.props['sourceId'] ?? ''),
          targetId: String(el.props['targetId'] ?? ''),
        });
      } else {
        nodes.push({
          id: el.id,
          kind: el.type,
          x: el.x,
          y: el.y,
          width: el.width,
          height: el.height,
        });
      }
    }
    const res = tidySubtreeLayout(nodes, edges, { rootNodeId, direction });
    if (res.ok) {
      const mutations: Mutation[] = [];
      for (const [id, pos] of res.positions.entries()) {
        mutations.push({ kind: 'set_fields', elementId: id, fields: { x: pos.x, y: pos.y } });
      }
      if (mutations.length > 0) {
        this.applyLocalMutations(mutations, '整理局部子树', 'layout_batch');
      }
    }
    return res;
  }

  // ── 16:9 Frame Presentation Mode ───────────────────────────────────────────

  public enterPresentation(startFrameId?: string): PresentationState {
    const st = this.presenter.enter(this.elements.values(), this.camera, startFrameId);
    this.emit('web.presenter.state_changed', st);
    return st;
  }

  public nextFrame(): PresentationState {
    const st = this.presenter.nextFrame(this.camera.width, this.camera.height);
    this.emit('web.presenter.state_changed', st);
    return st;
  }

  public prevFrame(): PresentationState {
    const st = this.presenter.prevFrame(this.camera.width, this.camera.height);
    this.emit('web.presenter.state_changed', st);
    return st;
  }

  public jumpToFrame(index: number): PresentationState {
    const st = this.presenter.retargetToFrame(index, this.camera.width, this.camera.height);
    this.emit('web.presenter.state_changed', st);
    return st;
  }

  public exitPresentation(): void {
    this.presenter.exit(this.camera);
    this.renderer.markAllDirty();
    this.emit('web.presenter.state_changed', this.presenter.getState());
  }

  public getPerfStats(): CanvasPerfStats {
    return this.renderer.getPerfStats(this.camera, this.elements.size);
  }

  private emitViewportChanged(): void {
    const lodTier = resolveLodTier(this.camera.zoom, this.renderer.getPerfStats(this.camera, this.elements.size).visibleNodes);
    this.emit('web.viewport.changed', {
      x: this.camera.x,
      y: this.camera.y,
      zoom: this.camera.zoom,
      lodTier,
    });
  }

  private emitHistoryChanged(): void {
    this.emit('web.history.stack_changed', {
      canUndo: this.undoManager.canUndo,
      canRedo: this.undoManager.canRedo,
      depth: this.undoManager.depth,
    });
  }
}
