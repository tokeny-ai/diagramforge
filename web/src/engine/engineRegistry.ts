import type { CanvasEngine } from '@canvas-engine/index.ts';
import type { RoomSyncBridge } from './wsClient.ts';
import type { DynamicOverlayState } from './canvasDecorator.ts';

/**
 * Module-level imperative bridge to the active CanvasEngine & RoomSyncBridge.
 * Keeps 60 FPS hot-path objects completely outside React/Zustand state trees (D07 §1.2).
 */
class EngineRegistry {
  public engine: CanvasEngine | null = null;
  public sync: RoomSyncBridge | null = null;
  public overlay: DynamicOverlayState = {};
  private onOpenTextEditor: ((elementId: string) => void) | null = null;

  public get syncBridge(): RoomSyncBridge | null {
    return this.sync;
  }

  public bind(engine: CanvasEngine | null, sync: RoomSyncBridge | null): void {
    this.engine = engine;
    this.sync = sync;
  }

  public setTextEditorTrigger(fn: ((elementId: string) => void) | null): void {
    this.onOpenTextEditor = fn;
  }

  public triggerTextEditor(elementId: string): void {
    this.onOpenTextEditor?.(elementId);
  }

  public setAiPreview(elements: DynamicOverlayState['aiPreviewElements']): void {
    this.overlay.aiPreviewElements = elements;
    this.engine?.renderer.markDynamicDirty();
  }

  public setHighlightedIds(ids: string[] | null): void {
    this.overlay.highlightedIds = ids && ids.length > 0 ? new Set(ids) : null;
    this.engine?.renderer.markDynamicDirty();
  }
}

export const engineRegistry = new EngineRegistry();
