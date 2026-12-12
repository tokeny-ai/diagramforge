import {
  CanvasEngine,
  fnv1a32,
  isContainerType,
  q2,
  type ElementType,
  type RenderStyle,
  type SceneDocument,
  type SceneElement,
} from '@canvas-engine/index.ts';
import type { SemanticPatchV1 } from '@/lib/types.ts';
import { engineRegistry } from './engineRegistry.ts';
import {
  applySemanticPatchLocally,
  applyServerCompiledMutations,
  buildElementWithLayout,
  fitCameraToBounds,
  replaceSceneAsAtomicUndoBatch,
} from './sceneBridge.ts';

const VALID_TYPES: ReadonlySet<ElementType> = new Set<ElementType>([
  'shape',
  'icon',
  'wireframe',
  'sticky',
  'text',
  'er_table',
  'uml_class',
  'image',
  'freehand',
  'group',
  'swimlane',
  'frame',
  'edge',
]);

function normalizeType(raw: unknown): ElementType {
  const s = typeof raw === 'string' ? raw.trim() : '';
  if (s === 'edge' || s.startsWith('edge.')) return 'edge';
  if (VALID_TYPES.has(s as ElementType)) return s as ElementType;
  return 'shape';
}

function sanitizeZ(raw: unknown, fallback = 'a0'): string {
  const s = typeof raw === 'string' ? raw.trim() : '';
  if (s && /^[0-9A-Za-z]{1,64}$/.test(s)) return s;
  return fallback;
}

export interface ProgressiveVisualProgress {
  visibleCount: number;
  totalTargetCount: number;
  activeLabel?: string;
  activeElementId?: string;
}

export interface ProgressiveStartOptions {
  isFullGenerate: boolean;
  onVisualProgress?: (info: ProgressiveVisualProgress) => void;
}

export interface AtomicCommitInput {
  finalScene?: SceneDocument | null;
  mutations?: ReadonlyArray<Record<string, unknown>> | null;
  patch?: SemanticPatchV1 | null;
  summary: string;
  isPatchMode: boolean;
  docId?: string;
}

/**
 * ProgressiveCanvasPlayer renders live ReAct `ai.canvas_step` updates directly onto
 * CanvasEngine's visual projection (`engine.elements` + `engine.spatial`) wave-by-wave
 * WITHOUT polluting `engine.crdtState` or spamming intermediate undo entries / WS ops.
 *
 * When the Agent finishes, `commitAtomic` restores the untouched CRDT projection in the
 * same synchronous tick and commits the net change as ONE single Ctrl+Z UndoTransaction.
 */
export class ProgressiveCanvasPlayer {
  private engine: CanvasEngine | null = null;
  private isFullGenerate = true;
  private hasReceivedFirstStep = false;
  private latestTargetMap = new Map<string, SceneElement>();
  private revealedIds = new Set<string>();
  private revealQueue: string[] = [];
  private waveTimer: ReturnType<typeof setTimeout> | null = null;
  private clearHighlightTimer: ReturnType<typeof setTimeout> | null = null;
  private onVisualProgress?: (info: ProgressiveVisualProgress) => void;
  private stepCount = 0;
  /** Renderer style before a streamed step overrode it; restored on commit/rollback. */
  private preRunRenderStyle: RenderStyle | null = null;

  public start(engine: CanvasEngine, opts: ProgressiveStartOptions): void {
    this.stopTimers();
    this.engine = engine;
    this.isFullGenerate = opts.isFullGenerate;
    this.onVisualProgress = opts.onVisualProgress;
    this.hasReceivedFirstStep = false;
    this.preRunRenderStyle = null;
    this.stepCount = 0;
    this.latestTargetMap.clear();
    this.revealQueue = [];
    this.revealedIds.clear();

    // In incremental patch mode, existing elements start out already revealed
    if (!opts.isFullGenerate) {
      for (const [id, el] of engine.elements.entries()) {
        if (!el.isDeleted) {
          this.revealedIds.add(id);
        }
      }
    }

    engineRegistry.setAiPreview(null);
    engineRegistry.setHighlightedIds(null);
  }

  public getStepCount(): number {
    return this.stepCount;
  }

  public enqueueCanvasStep(
    stepScene: SceneDocument,
    _addedIds?: readonly string[],
    updatedIds?: readonly string[],
  ): void {
    const engine = this.engine;
    if (!engine || engine.readOnly || !stepScene?.elements) return;

    this.stepCount += 1;
    const nextMap = new Map<string, SceneElement>();

    for (const [key, rawEl] of Object.entries(stepScene.elements)) {
      if (!rawEl || rawEl.isDeleted) continue;
      const id = rawEl.id || key;
      if (!id) continue;
      const type = normalizeType(rawEl.type);
      const base: SceneElement = {
        ...rawEl,
        id,
        type,
        parentId: typeof rawEl.parentId === 'string' ? rawEl.parentId : '',
        x: Number.isFinite(rawEl.x) ? q2(rawEl.x) : 0,
        y: Number.isFinite(rawEl.y) ? q2(rawEl.y) : 0,
        width: Number.isFinite(rawEl.width) ? q2(Math.max(0, rawEl.width)) : type === 'edge' ? 10 : 164,
        height: Number.isFinite(rawEl.height) ? q2(Math.max(0, rawEl.height)) : type === 'edge' ? 10 : 76,
        angle: Number.isFinite(rawEl.angle) ? q2(rawEl.angle) : 0,
        opacity: typeof rawEl.opacity === 'number' && Number.isFinite(rawEl.opacity) ? rawEl.opacity : 1,
        zIndex: sanitizeZ(rawEl.zIndex, 'a0'),
        locked: Boolean(rawEl.locked),
        roughSeed: rawEl.roughSeed > 0 ? Math.floor(rawEl.roughSeed) >>> 0 : fnv1a32(id),
        style: rawEl.style ? { ...rawEl.style } : {},
        label: rawEl.label ? { ...rawEl.label } : null,
        props: rawEl.props ? { ...rawEl.props } : {},
        metadata: rawEl.metadata ? { ...rawEl.metadata } : undefined,
        isDeleted: false,
      };
      const prepared =
        type !== 'edge' && base.label?.text ? buildElementWithLayout(engine, base) : base;
      nextMap.set(id, prepared);
    }

    this.latestTargetMap = nextMap;

    // On first step of a full diagram generation, clear previous canvas elements visually so new nodes build cleanly
    if (!this.hasReceivedFirstStep) {
      this.hasReceivedFirstStep = true;
      if (this.isFullGenerate) {
        engine.elements.clear();
        this.revealedIds.clear();
      }
      if (stepScene.renderStyle === 'sketch' || stepScene.renderStyle === 'formal') {
        this.preRunRenderStyle = engine.renderer.renderStyle;
        engine.renderer.renderStyle = stepScene.renderStyle;
      }
    }

    // 1. Remove any revealed element that was deleted in this step (e.g. self-correction cleanup)
    let visualChanged = false;
    for (const existingId of Array.from(engine.elements.keys())) {
      if (!nextMap.has(existingId)) {
        engine.elements.delete(existingId);
        this.revealedIds.delete(existingId);
        visualChanged = true;
      }
    }

    // 2. Immediately update coordinates/routes/labels of ALREADY-revealed elements
    const highlightedCorrected: string[] = [];
    const updatedSet = new Set(updatedIds ?? []);
    for (const id of Array.from(this.revealedIds)) {
      const updatedEl = nextMap.get(id);
      if (!updatedEl) continue;
      const prevEl = engine.elements.get(id);
      engine.elements.set(id, updatedEl);
      visualChanged = true;
      if (
        prevEl &&
        updatedSet.has(id) &&
        (prevEl.label?.text !== updatedEl.label?.text ||
          Math.abs(prevEl.x - updatedEl.x) > 2 ||
          Math.abs(prevEl.y - updatedEl.y) > 2)
      ) {
        highlightedCorrected.push(id);
      }
    }

    // 3. Rebuild revealQueue for all not-yet-revealed elements in natural reading/flow order
    const queuedSet = new Set<string>();
    const unrevealedContainers: SceneElement[] = [];
    const unrevealedNodes: SceneElement[] = [];
    const unrevealedEdges: SceneElement[] = [];

    for (const el of nextMap.values()) {
      if (this.revealedIds.has(el.id)) continue;
      if (el.type === 'edge') {
        unrevealedEdges.push(el);
      } else if (isContainerType(el.type)) {
        unrevealedContainers.push(el);
      } else {
        unrevealedNodes.push(el);
      }
    }

    const readingSort = (a: SceneElement, b: SceneElement) => {
      if (Math.abs(a.y - b.y) > 28) return a.y - b.y;
      return a.x - b.x;
    };
    unrevealedContainers.sort(readingSort);
    unrevealedNodes.sort(readingSort);

    // Interleave edges right after both their sourceId and targetId become visible!
    const simVisible = new Set<string>(this.revealedIds);
    const orderedIds: string[] = [];

    const flushReadyEdges = () => {
      for (const edge of unrevealedEdges) {
        if (queuedSet.has(edge.id)) continue;
        const props = edge.props as Record<string, unknown> | undefined;
        const src = typeof props?.sourceId === 'string' ? props.sourceId : '';
        const dst = typeof props?.targetId === 'string' ? props.targetId : '';
        if ((!src || simVisible.has(src)) && (!dst || simVisible.has(dst))) {
          orderedIds.push(edge.id);
          queuedSet.add(edge.id);
          simVisible.add(edge.id);
        }
      }
    };

    for (const c of unrevealedContainers) {
      orderedIds.push(c.id);
      queuedSet.add(c.id);
      simVisible.add(c.id);
      flushReadyEdges();
    }
    for (const n of unrevealedNodes) {
      orderedIds.push(n.id);
      queuedSet.add(n.id);
      simVisible.add(n.id);
      flushReadyEdges();
    }
    for (const e of unrevealedEdges) {
      if (!queuedSet.has(e.id)) {
        orderedIds.push(e.id);
        queuedSet.add(e.id);
      }
    }

    this.revealQueue = orderedIds;

    if (visualChanged) {
      engine.spatial.bulkLoad(engine.elements.values());
      engine.renderer.markAllDirty();
      if (engine.elements.size > 0) {
        fitCameraToBounds(engine, undefined, 72);
      }
      if (highlightedCorrected.length > 0 && this.revealQueue.length === 0) {
        engineRegistry.setHighlightedIds(highlightedCorrected.slice(0, 6));
        this.scheduleClearHighlight(650);
      }
    }

    this.ensureWaveTimerRunning();
  }

  private ensureWaveTimerRunning(): void {
    if (this.waveTimer !== null || this.revealQueue.length === 0) return;

    const tick = () => {
      this.waveTimer = null;
      const engine = this.engine;
      if (!engine || engine.readOnly || this.revealQueue.length === 0) {
        this.scheduleClearHighlight(550);
        return;
      }

      const nextId = this.revealQueue.shift()!;
      const el = this.latestTargetMap.get(nextId);
      if (!el) {
        this.ensureWaveTimerRunning();
        return;
      }

      engine.elements.set(el.id, el);
      this.revealedIds.add(el.id);

      // If more than 24 items remain, batch 2 items in one frame so playback stays snappy
      const batchIds = [el.id];
      if (this.revealQueue.length > 24) {
        const secondId = this.revealQueue.shift();
        const secondEl = secondId ? this.latestTargetMap.get(secondId) : undefined;
        if (secondEl) {
          engine.elements.set(secondEl.id, secondEl);
          this.revealedIds.add(secondEl.id);
          batchIds.push(secondEl.id);
        }
      }

      engine.spatial.bulkLoad(engine.elements.values());
      engine.renderer.markAllDirty();
      engineRegistry.setHighlightedIds(batchIds);
      fitCameraToBounds(engine, undefined, 72);

      const rawLabel =
        el.type === 'edge'
          ? ((el.props as Record<string, unknown> | undefined)?.edgeLabel as { text?: string } | undefined)
              ?.text
          : el.label?.text;
      const cleanLabel = rawLabel ? rawLabel.split('\n')[0]?.trim() : undefined;

      this.onVisualProgress?.({
        visibleCount: this.revealedIds.size,
        totalTargetCount: this.latestTargetMap.size,
        activeLabel: cleanLabel || undefined,
        activeElementId: el.id,
      });

      if (this.revealQueue.length > 0) {
        const delayMs =
          this.revealQueue.length > 14
            ? 38
            : el.type === 'edge'
              ? 44
              : isContainerType(el.type)
                ? 60
                : 72;
        this.waveTimer = globalThis.setTimeout(tick, delayMs);
      } else {
        this.scheduleClearHighlight(650);
      }
    };

    // Kick off the very first element of a newly arrived step immediately!
    tick();
  }

  public commitAtomic(input: AtomicCommitInput): { appliedCount: number; txId: string | null } {
    this.stopTimers();
    const engine = this.engine;
    if (!engine || engine.readOnly) {
      return { appliedCount: 0, txId: null };
    }

    engineRegistry.setAiPreview(null);

    // Restore untouched pre-run CRDT projection synchronously right before atomic diff & commit
    engine.rebuildProjectionAndSpatial();
    this.restorePreRunRenderStyle(engine);

    const beforeTopTxId =
      engine.undoManager.undoStack[engine.undoManager.undoStack.length - 1]?.txId ?? null;

    let appliedCount = 0;
    const hasScene = Boolean(
      input.finalScene && Object.keys(input.finalScene.elements || {}).length > 0,
    );
    const hasMutations = Array.isArray(input.mutations) && input.mutations.length > 0;

    if (input.isPatchMode && hasMutations && input.mutations) {
      appliedCount = applyServerCompiledMutations(
        engine,
        input.mutations,
        input.summary || 'AI 增量变更',
      );
    } else if (hasScene && input.finalScene) {
      const normalizedScene: SceneDocument = {
        ...input.finalScene,
        docId: input.docId ?? engine.docId,
      };
      appliedCount = replaceSceneAsAtomicUndoBatch(
        engine,
        normalizedScene,
        input.summary || 'AI 生成图表',
      );
    } else if (hasMutations && input.mutations) {
      appliedCount = applyServerCompiledMutations(
        engine,
        input.mutations,
        input.summary || 'AI 增量变更',
      );
    } else if (input.patch) {
      appliedCount = applySemanticPatchLocally(engine, input.patch);
    }

    if (appliedCount > 0 && !input.isPatchMode) {
      fitCameraToBounds(engine, undefined, 68);
    }

    this.scheduleClearHighlight(650);

    const afterTopTxId =
      engine.undoManager.undoStack[engine.undoManager.undoStack.length - 1]?.txId ?? null;
    const committedTxId = afterTopTxId && afterTopTxId !== beforeTopTxId ? afterTopTxId : null;

    this.engine = null;
    return { appliedCount, txId: committedTxId };
  }

  public abortAndRollback(): void {
    this.stopTimers();
    engineRegistry.setAiPreview(null);
    engineRegistry.setHighlightedIds(null);
    if (this.engine) {
      this.engine.rebuildProjectionAndSpatial();
      this.restorePreRunRenderStyle(this.engine);
      this.engine.renderer.markAllDirty();
      this.engine = null;
    }
  }

  private restorePreRunRenderStyle(engine: CanvasEngine): void {
    if (this.preRunRenderStyle !== null) {
      engine.renderer.setRenderStyle(this.preRunRenderStyle);
      this.preRunRenderStyle = null;
    }
  }

  private scheduleClearHighlight(delayMs: number): void {
    if (this.clearHighlightTimer !== null) {
      globalThis.clearTimeout(this.clearHighlightTimer);
    }
    this.clearHighlightTimer = globalThis.setTimeout(() => {
      this.clearHighlightTimer = null;
      engineRegistry.setHighlightedIds(null);
    }, delayMs);
  }

  private stopTimers(): void {
    if (this.waveTimer !== null) {
      globalThis.clearTimeout(this.waveTimer);
      this.waveTimer = null;
    }
    if (this.clearHighlightTimer !== null) {
      globalThis.clearTimeout(this.clearHighlightTimer);
      this.clearHighlightTimer = null;
    }
  }
}
