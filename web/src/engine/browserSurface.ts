import type {
  Canvas2DContextLike,
  CanvasLike,
  CanvasSurfaceAdapter,
} from '@canvas-engine/index.ts';

/**
 * Bridges three real HTML5 <canvas> elements (bg, static, dynamic)
 * directly to the pure-TS headless CanvasEngine via CanvasSurfaceAdapter.
 */
export function createBrowserSurfaceAdapter(
  container: HTMLElement,
  bgCanvas: HTMLCanvasElement,
  staticCanvas: HTMLCanvasElement,
  dynamicCanvas: HTMLCanvasElement,
): CanvasSurfaceAdapter {
  const measureCanvas = document.createElement('canvas');
  measureCanvas.width = 4;
  measureCanvas.height = 4;
  const measureCtx = measureCanvas.getContext('2d') as unknown as Canvas2DContextLike;

  // Return the REAL HTMLCanvasElement / OffscreenCanvas instances directly so
  // native CanvasRenderingContext2D.drawImage() accepts them without TypeError.
  return {
    bgCanvas: bgCanvas as unknown as CanvasLike,
    staticCanvas: staticCanvas as unknown as CanvasLike,
    dynamicCanvas: dynamicCanvas as unknown as CanvasLike,
    createOffscreenCanvas(width: number, height: number): CanvasLike {
      if (typeof OffscreenCanvas !== 'undefined') {
        return new OffscreenCanvas(Math.max(1, width), Math.max(1, height)) as unknown as CanvasLike;
      }
      const fallback = document.createElement('canvas');
      fallback.width = Math.max(1, width);
      fallback.height = Math.max(1, height);
      return fallback as unknown as CanvasLike;
    },
    getViewportSize() {
      const rect = container.getBoundingClientRect();
      return {
        width: Math.max(1, Math.round(rect.width)),
        height: Math.max(1, Math.round(rect.height)),
        dpr: window.devicePixelRatio || 1,
      };
    },
    requestAnimationFrame(cb: (ts: number) => void): number {
      return window.requestAnimationFrame(cb);
    },
    cancelAnimationFrame(id: number): void {
      window.cancelAnimationFrame(id);
    },
    measureCanvasContext(): Canvas2DContextLike {
      return measureCtx;
    },
  };
}
