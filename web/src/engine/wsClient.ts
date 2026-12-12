import {
  decodeSnapshotPayload,
  type CanvasEngine,
  type ChunkedOpBatch,
  type DecodedSnapshot,
  type Mutation,
  type OpAckPayload,
  type OpBatchPayload,
  type PresenceUpdatePayload,
  type RemoteOpBatch,
  type SerializedLWWDocumentState,
  type WSFrame,
} from '@canvas-engine/index.ts';
import { api, type DocumentSummaryWithPreview } from '@/lib/api.ts';
import {
  clearPendingOpsForDoc,
  enqueuePendingOp,
  listPendingOps,
  removePendingOp,
  saveCachedScene,
} from '@/lib/idb.ts';
import type { OnlinePeerMeta } from '@/lib/types.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

export type SyncConnectionState = 'connecting' | 'synced' | 'reconnecting' | 'offline';

type WorkbenchCollabSlice = {
  followingPeerId?: string | null;
  setFollowingPeerId?: (peerId: string | null) => void;
};

export interface RoomSyncCallbacks {
  onStatusChange: (status: SyncConnectionState) => void;
  onPeersChange: (peers: OnlinePeerMeta[]) => void;
  onSceneRemoteUpdate: () => void;
  onSaved: (ts: number) => void;
  onPendingCountChange?: (count: number) => void;
  onPeerViewport?: (clientId: string, viewport: { x: number; y: number; zoom: number }) => void;
}

function localizeWsErrorToast(code: string, serverMessage: string): { title: string; description: string } {
  const msg = serverMessage.trim();
  switch (code) {
    case 'DFG_COL_TEXT_LOCK_CONFLICT':
      return {
        title: '文本正在被其他协作者编辑',
        description: msg || '请等待对方完成编辑后再修改该图元文本',
      };
    case 'DFG_COL_READONLY_FORBIDDEN':
      return {
        title: '当前文档为只读权限',
        description: msg || '你的账号无权同步修改此画布，变更仅保留在本地',
      };
    case 'DFG_COL_CLOCK_DRIFT_EXCEEDED':
      return {
        title: '本地系统时钟偏差过大',
        description: msg || '请校准设备时间后刷新页面以恢复实时协作同步',
      };
    case 'DFG_COL_DOC_NOT_FOUND':
    case 'DFG_DOC_NOT_FOUND':
      return {
        title: '文档不存在或已被删除',
        description: msg || '实时协作连接已停止',
      };
    default:
      return {
        title: '实时协作同步提示',
        description: msg || code || '服务端拒绝了当前同步操作',
      };
  }
}

/**
 * Bridges CanvasEngine CRDT operations & Presence frames with the Go WebSocket room
 * `/ws/v1/rooms/{docId}` plus debounced REST scene persistence + IndexedDB offline queue.
 */
export class RoomSyncBridge {
  private readonly engine: CanvasEngine;
  private readonly callbacks: RoomSyncCallbacks;
  private ws: WebSocket | null = null;
  private closed = false;
  private retryCount = 0;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private saveTimer: ReturnType<typeof setTimeout> | null = null;
  private lastPresenceSentAt = 0;
  private lastViewportPresenceSentAt = 0;
  private applyingFollowCamera = false;
  private followRafId: number | null = null;
  private followTarget: { x: number; y: number; zoom: number } | null = null;
  private followLastTs = 0;
  private peers = new Map<string, OnlinePeerMeta>();
  private unsubCommitted: (() => void) | null = null;
  private pendingCount = 0;
  private replayingPending = false;
  private dirtySinceSave = false;

  constructor(engine: CanvasEngine, callbacks: RoomSyncCallbacks) {
    this.engine = engine;
    this.callbacks = callbacks;

    this.unsubCommitted = engine.on('web.op.committed', ({ chunks }) => {
      this.dirtySinceSave = true;
      void this.handleLocalChunks(chunks);
      this.scheduleRestSave();
    });
  }

  private applySavedMetaToStore(meta?: DocumentSummaryWithPreview): void {
    if (!meta?.id) return;
    const docStore = useDocumentStore.getState();
    docStore.setDocuments(
      docStore.documents.map((d) =>
        d.id === meta.id
          ? {
              ...d,
              title: meta.title || d.title,
              elementCount: meta.elementCount ?? d.elementCount,
              frameCount: meta.frameCount ?? d.frameCount,
              updatedAt: meta.updatedAt ?? Date.now(),
              ...(meta.thumbnailSvg ? { thumbnailSvg: meta.thumbnailSvg } : {}),
            }
          : d,
      ),
    );
  }

  public getPendingCount(): number {
    return this.pendingCount;
  }

  private setPendingCount(next: number): void {
    const safe = Math.max(0, next);
    if (this.pendingCount !== safe) {
      this.pendingCount = safe;
      this.callbacks.onPendingCountChange?.(safe);
    }
  }

  private async refreshPendingCount(): Promise<number> {
    try {
      const list = await listPendingOps(this.engine.tenantId, this.engine.docId);
      this.setPendingCount(list.length);
      return list.length;
    } catch {
      return this.pendingCount;
    }
  }

  public start(): void {
    this.closed = false;
    void this.refreshPendingCount();
    void this.connect();
  }

  public stop(): void {
    const shouldFlushOnLeave =
      (Boolean(this.saveTimer) || this.dirtySinceSave) && !this.engine.readOnly;
    const docId = this.engine.docId;
    const tenantId = this.engine.tenantId;
    const leaveScene = shouldFlushOnLeave ? this.engine.crdtState.projectSceneDocument() : null;

    if (leaveScene) {
      // Best-effort non-blocking scene + thumbnail sync before clearing timers / closing WS
      void saveCachedScene(tenantId, docId, leaveScene);
      void api
        .saveDocumentScene(docId, leaveScene)
        .then((res) => {
          if (res?.meta) {
            this.applySavedMetaToStore(res.meta);
          }
        })
        .catch(() => {
          // Non-blocking best-effort flush on navigate away
        });
    }

    this.closed = true;
    this.dirtySinceSave = false;
    this.cancelFollowAnimation();
    this.unsubCommitted?.();
    this.unsubCommitted = null;
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.saveTimer) {
      clearTimeout(this.saveTimer);
      this.saveTimer = null;
    }
    if (this.ws) {
      try {
        this.ws.close(1000, 'client_leave');
      } catch {
        // ignore
      }
      this.ws = null;
    }
  }

  public async flushSaveNow(): Promise<{ syncedRemote: boolean }> {
    if (this.saveTimer) {
      clearTimeout(this.saveTimer);
      this.saveTimer = null;
    }
    const scene = this.engine.crdtState.projectSceneDocument();
    await saveCachedScene(this.engine.tenantId, this.engine.docId, scene);
    if (this.engine.readOnly) {
      return { syncedRemote: false };
    }
    try {
      const res = await api.saveDocumentScene(this.engine.docId, scene);
      this.dirtySinceSave = false;
      if (res?.meta) {
        this.applySavedMetaToStore(res.meta);
      }
      this.callbacks.onSaved(Date.now());
      return { syncedRemote: true };
    } catch {
      // Offline or read-only: cached in IDB already; do NOT fire onSaved
      return { syncedRemote: false };
    }
  }

  public isApplyingFollowCamera(): boolean {
    return this.applyingFollowCamera;
  }

  public cancelFollowAnimation(): void {
    if (this.followRafId !== null && typeof window !== 'undefined') {
      window.cancelAnimationFrame(this.followRafId);
    }
    this.followRafId = null;
    this.followTarget = null;
  }

  public followToViewport(target: { x: number; y: number; zoom: number }): void {
    if (this.closed) return;
    if (typeof window === 'undefined' || typeof window.requestAnimationFrame !== 'function') {
      this.applyingFollowCamera = true;
      try {
        this.engine.setCamera(target.x, target.y, target.zoom);
      } finally {
        this.applyingFollowCamera = false;
      }
      return;
    }

    this.followTarget = { x: target.x, y: target.y, zoom: target.zoom };
    if (this.followRafId !== null) return;

    this.followLastTs = performance.now();
    const step = (now: number) => {
      this.followRafId = null;
      const goal = this.followTarget;
      const wb = useWorkbenchStore.getState() as ReturnType<typeof useWorkbenchStore.getState> & WorkbenchCollabSlice;
      if (this.closed || !goal || !wb.followingPeerId) {
        this.followTarget = null;
        return;
      }

      const dt = Math.min(0.05, Math.max(0.001, (now - this.followLastTs) / 1000));
      this.followLastTs = now;
      const alpha = 1 - Math.exp(-dt * 14);
      const cam = this.engine.camera;
      const dx = goal.x - cam.x;
      const dy = goal.y - cam.y;
      const dz = goal.zoom - cam.zoom;
      const done = Math.abs(dx) < 0.5 && Math.abs(dy) < 0.5 && Math.abs(dz) < 0.002;

      this.applyingFollowCamera = true;
      try {
        if (done) {
          this.engine.setCamera(goal.x, goal.y, goal.zoom);
        } else {
          this.engine.setCamera(cam.x + dx * alpha, cam.y + dy * alpha, cam.zoom + dz * alpha);
        }
      } finally {
        this.applyingFollowCamera = false;
      }

      if (done) {
        this.followTarget = null;
      } else {
        this.followRafId = window.requestAnimationFrame(step);
      }
    };

    this.followRafId = window.requestAnimationFrame(step);
  }

  public sendPresence(payload: PresenceUpdatePayload): void {
    const now = performance.now();
    // Hard throttle <= 30 Hz for cursor/laser (D07 §5.3.2); ~100ms guard for viewport
    if (payload.kind === 'cursor' || payload.kind === 'laser') {
      if (now - this.lastPresenceSentAt < 34) {
        return;
      }
      this.lastPresenceSentAt = now;
    } else if (payload.kind === 'viewport') {
      if (now - this.lastViewportPresenceSentAt < 100) {
        return;
      }
      this.lastViewportPresenceSentAt = now;
    }
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return;

    const normalizedPayload: PresenceUpdatePayload =
      payload.kind === 'selection'
        ? {
            ...payload,
            selectionIds: payload.selectionIds ?? payload.selection ?? [],
            selection: payload.selection ?? payload.selectionIds ?? [],
          }
        : payload;

    const frame: WSFrame<PresenceUpdatePayload> = {
      v: 1,
      type: 'presence.update',
      docId: this.engine.docId,
      clientId: this.engine.clientId,
      seq: 0,
      ts: Date.now(),
      payload: normalizedPayload,
    };
    try {
      this.ws.send(JSON.stringify(frame));
    } catch {
      // ignore transient ws errors
    }
  }

  private scheduleRestSave(): void {
    // Skip redundant 900ms REST autosave while live WS sync is open (IDB cache is still updated immediately,
    // and explicit flushSaveNow() is called on manual Ctrl+S / import / PDF export).
    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      return;
    }
    if (this.saveTimer) clearTimeout(this.saveTimer);
    this.saveTimer = setTimeout(() => {
      void this.flushSaveNow();
    }, 900);
  }

  private async handleLocalChunks(chunks: ChunkedOpBatch[]): Promise<void> {
    const scene = this.engine.crdtState.projectSceneDocument();
    void saveCachedScene(this.engine.tenantId, this.engine.docId, scene);

    for (const ch of chunks) {
      await enqueuePendingOp(ch.record);
      this.setPendingCount(this.pendingCount + 1);
      if (this.ws && this.ws.readyState === WebSocket.OPEN) {
        try {
          this.ws.send(JSON.stringify(ch.frame));
        } catch {
          // stays queued in IDB
        }
      }
    }
  }

  /**
   * Loads all unacked offline operations for this document from IndexedDB and replays
   * them in FIFO order over the open WebSocket (idempotent via clientOpId on the server).
   */
  private async replayPendingOps(): Promise<void> {
    if (this.closed || this.replayingPending || !this.ws || this.ws.readyState !== WebSocket.OPEN) {
      return;
    }
    this.replayingPending = true;
    try {
      const pending = await listPendingOps(this.engine.tenantId, this.engine.docId);
      this.setPendingCount(pending.length);
      if (pending.length === 0) return;

      for (const rec of pending) {
        if (this.closed || !this.ws || this.ws.readyState !== WebSocket.OPEN) break;
        let mutations: Mutation[];
        try {
          mutations = JSON.parse(rec.mutationsJson) as Mutation[];
        } catch {
          await removePendingOp(rec.localOpId);
          continue;
        }
        if (!Array.isArray(mutations) || mutations.length === 0) {
          await removePendingOp(rec.localOpId);
          continue;
        }
        const frame: WSFrame<OpBatchPayload> = {
          v: 1,
          type: 'op.batch',
          docId: rec.docId || this.engine.docId,
          clientId: this.engine.clientId,
          seq: 0,
          ts: Date.now(),
          payload: {
            clientOpId: rec.clientOpId,
            txId: rec.txId,
            opKind: rec.opKind,
            hlc: rec.hlc,
            mutations,
          },
        };
        try {
          this.ws.send(JSON.stringify(frame));
        } catch {
          break;
        }
      }
    } finally {
      this.replayingPending = false;
    }
  }

  private async connect(): Promise<void> {
    if (this.closed || typeof WebSocket === 'undefined') return;
    this.callbacks.onStatusChange(this.retryCount === 0 ? 'connecting' : 'reconnecting');

    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    let url = `${proto}//${window.location.host}/ws/v1/rooms/${encodeURIComponent(this.engine.docId)}`;

    try {
      const ticketRes = await api.createWsTicket(this.engine.docId);
      if (this.closed) return;
      if (ticketRes.ticket) {
        url = `${url}?ticket=${encodeURIComponent(ticketRes.ticket)}`;
      }
    } catch {
      // Fallback to direct cookie-based WS URL when ws-ticket endpoint is unavailable
      if (this.closed) return;
    }

    try {
      const ws = new WebSocket(url);
      ws.binaryType = 'arraybuffer';
      this.ws = ws;

      ws.onopen = () => {
        if (this.closed) {
          ws.close();
          return;
        }
        this.retryCount = 0;
        this.callbacks.onStatusChange('synced');
      };

      ws.onmessage = (ev) => {
        if (ev.data instanceof ArrayBuffer) {
          void this.handleBinarySnapshot(new Uint8Array(ev.data));
          return;
        }
        if (typeof ev.data === 'string') {
          this.handleTextFrame(ev.data);
        }
      };

      ws.onclose = (ev) => {
        this.ws = null;
        if (this.closed) return;
        // Stop reconnecting on auth failure (4001), forbidden (4003), or soft-deleted/missing doc (4004)
        if (ev.code === 4001 || ev.code === 4003 || ev.code === 4004) {
          this.closed = ev.code === 4004;
          this.callbacks.onStatusChange('offline');
          return;
        }
        this.retryCount++;
        if (this.retryCount >= 3) {
          this.callbacks.onStatusChange('offline');
        } else {
          this.callbacks.onStatusChange('reconnecting');
        }
        const delay = Math.min(12_000, 600 * Math.pow(2, this.retryCount - 1));
        this.reconnectTimer = setTimeout(() => {
          void this.connect();
        }, delay);
      };

      ws.onerror = () => {
        // Handled cleanly in onclose
      };
    } catch {
      this.callbacks.onStatusChange('offline');
    }
  }

  private async applyDecodedSnapshot(decoded: DecodedSnapshot): Promise<void> {
    if (decoded.isRollback) {
      await clearPendingOpsForDoc(this.engine.tenantId, this.engine.docId);
      // Bridge stopped (doc switched / unmounted) while awaiting IDB: the engine is already destroyed
      if (this.closed) return;
      this.setPendingCount(0);
      this.engine.undoManager.clearOnRollback();
      this.engine.loadDecodedSnapshot(decoded, [], 'rollback');
    } else {
      const pending = await listPendingOps(this.engine.tenantId, this.engine.docId);
      if (this.closed) return;
      const res = this.engine.loadDecodedSnapshot(decoded, pending, 'resync');
      for (const droppedId of res.droppedOpIds) {
        await removePendingOp(droppedId);
      }
      for (const sanitizedRec of res.sanitizedPending) {
        await enqueuePendingOp(sanitizedRec);
      }
      this.setPendingCount(res.sanitizedPending.length);
      if (res.sanitizedPending.length > 0) {
        void this.replayPendingOps();
      }
    }
    this.callbacks.onSceneRemoteUpdate();
  }

  private async handleBinarySnapshot(bytes: Uint8Array): Promise<void> {
    try {
      const decoded = decodeSnapshotPayload(bytes);
      await this.applyDecodedSnapshot(decoded);
    } catch {
      // ignore corrupted binary frame
    }
  }

  private sendSyncRequest(): void {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return;
    this.ws.send(
      JSON.stringify({
        v: 1,
        type: 'sync.request',
        docId: this.engine.docId,
        clientId: this.engine.clientId,
        seq: this.engine.crdtState.seq,
        ts: Date.now(),
        payload: {
          lastSeq: this.engine.crdtState.seq,
          acceptBinarySnapshot: true,
        },
      }),
    );
  }

  private handleTextFrame(raw: string): void {
    let frame: WSFrame<Record<string, unknown>>;
    try {
      frame = JSON.parse(raw) as WSFrame<Record<string, unknown>>;
    } catch {
      return;
    }

    if (frame.type === 'sync.welcome') {
      const p = frame.payload || {};
      // Adopt server-assigned clientId BEFORE filtering peers and sending sync.request
      const serverClientId =
        typeof frame.clientId === 'string' && frame.clientId.trim()
          ? frame.clientId.trim()
          : typeof p.clientId === 'string' && p.clientId.trim()
            ? p.clientId.trim()
            : '';
      if (serverClientId) {
        this.engine.adoptClientId(serverClientId);
      }

      const peersArr = Array.isArray(p.peers) ? (p.peers as OnlinePeerMeta[]) : [];
      this.peers.clear();
      for (const peer of peersArr) {
        if (peer.clientId && peer.clientId !== this.engine.clientId) {
          this.peers.set(peer.clientId, peer);
        }
      }
      this.callbacks.onPeersChange(Array.from(this.peers.values()));
      if (typeof p.roomHLC === 'string' && p.roomHLC) {
        try {
          this.engine.hlcClock.receive(p.roomHLC);
        } catch {
          // ignore
        }
      }
      // Send sync.request for delta/snapshot catch-up & replay any offline-queued ops
      this.sendSyncRequest();
      void this.replayPendingOps();
      return;
    }

    if (frame.type === 'sync.delta') {
      const p = frame.payload || {};
      const ops = Array.isArray(p.ops) ? (p.ops as Array<Record<string, unknown>>) : [];
      let appliedAny = false;
      let maxSeq = this.engine.crdtState.seq;
      for (const op of ops) {
        const opSeq = Number(op.seq ?? 0);
        if (opSeq > maxSeq) maxSeq = opSeq;
        const muts = (op.effectiveMutations ?? op.mutations ?? []) as RemoteOpBatch['effectiveMutations'];
        const effectiveHlc = String(op.effectiveHlc ?? op.hlc ?? '');
        if (muts.length === 0 || !effectiveHlc) continue;
        const remote: RemoteOpBatch = {
          docId: frame.docId || this.engine.docId,
          clientId: String(op.clientId ?? ''),
          actorId: String(op.actorId ?? op.clientId ?? ''),
          txOwnerUserId: typeof op.txOwnerUserId === 'string' ? op.txOwnerUserId : undefined,
          txId: String(op.txId ?? ''),
          opKind: (op.opKind as RemoteOpBatch['opKind']) ?? 'mutation',
          seq: opSeq,
          effectiveHlc,
          effectiveMutations: muts,
        };
        this.engine.applyRemoteOpBatch(remote);
        appliedAny = true;
      }
      const toSeq = Number(p.toSeq ?? frame.seq ?? 0);
      if (toSeq > maxSeq) maxSeq = toSeq;
      if (maxSeq > this.engine.crdtState.seq) {
        this.engine.crdtState.seq = maxSeq;
      }
      if (appliedAny) {
        this.callbacks.onSceneRemoteUpdate();
      }
      if (p.hasMore === true) {
        this.sendSyncRequest();
      } else {
        void this.replayPendingOps();
      }
      return;
    }

    if (frame.type === 'sync.snapshot') {
      const p = (frame.payload || {}) as Record<string, unknown>;
      const baseState = (
        p.baseState && typeof p.baseState === 'object' ? p.baseState : p
      ) as unknown as SerializedLWWDocumentState;
      const baseSeq = Number(p.baseSeq ?? baseState.baseSeq ?? baseState.seq ?? frame.seq ?? 0);
      const isRollback = p.reason === 'rollback' || baseState.reason === 'rollback' || p.isRollback === true;
      const decoded: DecodedSnapshot = {
        baseSeq,
        baseState,
        rawBytes: raw.length,
        isRollback,
      };
      void this.applyDecodedSnapshot(decoded);
      return;
    }

    if (frame.type === 'error') {
      const p = frame.payload || {};
      const code = String(p.code ?? '');
      const serverMessage = typeof p.message === 'string' ? p.message : '';
      const clientOpId = typeof p.clientOpId === 'string' ? p.clientOpId : '';
      const retryable = p.retryable !== false;
      if (clientOpId && !retryable) {
        void removePendingOp(`lop_${clientOpId}`).then(() => this.refreshPendingCount());
      }
      // Suppress benign race when immediately editing a freshly created local topic before its op.batch lands on server
      if (/cannot acquire text lock on non-existent or deleted element/i.test(serverMessage)) {
        return;
      }
      const localized = localizeWsErrorToast(code, serverMessage);
      useWorkbenchStore.getState().pushToast({
        kind: 'warning',
        title: localized.title,
        description: localized.description,
      });
      if (code === 'DFG_COL_DOC_NOT_FOUND' || code === 'DFG_DOC_NOT_FOUND') {
        this.closed = true;
        this.callbacks.onStatusChange('offline');
        try {
          this.ws?.close(4004, 'doc_deleted');
        } catch {
          // ignore
        }
      }
      return;
    }

    if (frame.type === 'op.ack') {
      const ack = frame.payload as unknown as OpAckPayload;
      this.engine.handleOpAck(ack);
      if (ack.clientOpId) {
        void removePendingOp(`lop_${ack.clientOpId}`).then(() => this.refreshPendingCount());
      }
      if (ack.overriddenFields && ack.overriddenFields.length > 0) {
        useWorkbenchStore.getState().pushToast({
          kind: 'info',
          title: '协作者并发更新已自动合并',
          description: '部分属性已被协作者更新，已按最新时钟自动合并',
        });
      }
      return;
    }

    if (frame.type === 'op.batch' && frame.clientId !== this.engine.clientId) {
      const p = frame.payload || {};
      const remote: RemoteOpBatch = {
        docId: frame.docId,
        clientId: frame.clientId,
        actorId: String(p.actorId ?? frame.clientId),
        txOwnerUserId: typeof p.txOwnerUserId === 'string' ? p.txOwnerUserId : undefined,
        txId: String(p.txId ?? ''),
        opKind: (p.opKind as RemoteOpBatch['opKind']) ?? 'mutation',
        seq: frame.seq,
        effectiveHlc: String(p.effectiveHlc ?? p.hlc ?? ''),
        effectiveMutations: (p.effectiveMutations ?? p.mutations ?? []) as RemoteOpBatch['effectiveMutations'],
      };
      if (remote.effectiveMutations.length > 0 && remote.effectiveHlc) {
        this.engine.applyRemoteOpBatch(remote);
        if (frame.seq > this.engine.crdtState.seq) {
          this.engine.crdtState.seq = frame.seq;
        }
        this.callbacks.onSceneRemoteUpdate();
      }
      return;
    }

    if (frame.type === 'presence.update' && frame.clientId !== this.engine.clientId) {
      const pres = frame.payload as unknown as PresenceUpdatePayload;
      const wb = useWorkbenchStore.getState() as ReturnType<typeof useWorkbenchStore.getState> & WorkbenchCollabSlice;
      if (pres.kind === 'join') {
        this.peers.set(frame.clientId, {
          clientId: frame.clientId,
          actorId: pres.actorId || frame.clientId,
          displayName: pres.displayName || '协作者',
          color: pres.color || '#0EA5E9',
          role: 'editor',
        });
        this.callbacks.onPeersChange(Array.from(this.peers.values()));
      } else if (pres.kind === 'leave') {
        this.peers.delete(frame.clientId);
        this.callbacks.onPeersChange(Array.from(this.peers.values()));
        if (wb.followingPeerId === frame.clientId) {
          this.cancelFollowAnimation();
          wb.setFollowingPeerId?.(null);
        }
      } else if (!this.peers.has(frame.clientId)) {
        this.peers.set(frame.clientId, {
          clientId: frame.clientId,
          actorId: pres.actorId || frame.clientId,
          displayName: pres.displayName || '协作者',
          color: pres.color || '#0EA5E9',
          role: 'editor',
        });
        this.callbacks.onPeersChange(Array.from(this.peers.values()));
      }
      this.engine.updateRemotePresence(frame.clientId, pres);

      const vp = pres.viewport;
      if (
        vp &&
        Number.isFinite(vp.x) &&
        Number.isFinite(vp.y) &&
        Number.isFinite(vp.zoom)
      ) {
        this.callbacks.onPeerViewport?.(frame.clientId, vp);
        if (wb.followingPeerId === frame.clientId) {
          this.followToViewport(vp);
        }
      }
    }
  }
}
