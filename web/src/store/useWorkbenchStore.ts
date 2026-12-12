import { create } from 'zustand';
import { DEFAULT_CANVAS_PAGE_CONFIG, type CanvasPageConfig } from '@canvas-engine/index.ts';
import type { ToastItem } from '@/lib/types.ts';

export const MIN_CANVAS_WIDTH = 680;
export const LEFT_PANEL_WIDTH = 248;
export const RIGHT_INSPECTOR_WIDTH = 300;
export const DEFAULT_AI_DOCK_WIDTH = 380;
export const MIN_AI_DOCK_WIDTH = 320;
export const MAX_AI_DOCK_WIDTH = 760;

export type LeftTab = 'elements' | 'outline' | 'docs';
export type RightDrawerKind = 'none' | 'inspector' | 'ai' | 'import' | 'history';
export type AiPanelMode = 'closed' | 'floating' | 'docked';
export type ActiveModalKind =
  | 'none'
  | 'templates'
  | 'share'
  | 'byoi'
  | 'admin'
  | 'shortcuts';

export function isPerfDebugEnabled(): boolean {
  if (typeof window === 'undefined') return false;
  try {
    return new URLSearchParams(window.location.search).get('debug') === 'perf';
  } catch {
    return false;
  }
}

export type CanvasWheelMode = 'mouse' | 'trackpad';

export function getRightDrawerWidth(drawer: RightDrawerKind): number {
  if (drawer === 'ai' || drawer === 'import') return DEFAULT_AI_DOCK_WIDTH;
  if (drawer === 'inspector' || drawer === 'history') return RIGHT_INSPECTOR_WIDTH;
  return 0;
}

/**
 * Clamps the right-docked AI panel width to [MIN_AI_DOCK_WIDTH, MAX_AI_DOCK_WIDTH] while leaving
 * MIN_CANVAS_WIDTH for the canvas next to whichever side panels are open; never below the minimum.
 */
export function clampAiDockWidth(
  width: number,
  layout: { viewportWidth: number; leftOpen: boolean; rightDrawer: RightDrawerKind },
): number {
  if (!Number.isFinite(width)) return DEFAULT_AI_DOCK_WIDTH;
  const available =
    layout.viewportWidth -
    MIN_CANVAS_WIDTH -
    (layout.leftOpen ? LEFT_PANEL_WIDTH : 0) -
    getRightDrawerWidth(layout.rightDrawer);
  const max = Math.max(MIN_AI_DOCK_WIDTH, Math.min(MAX_AI_DOCK_WIDTH, available));
  return Math.round(Math.min(max, Math.max(MIN_AI_DOCK_WIDTH, width)));
}

/**
 * Responsive mutual-exclusion layout solver (D07 §6.5.2):
 * Guarantees center canvas width >= 680px at both 1440x900 and 1280x720.
 */
export function resolveWorkbenchLayout(
  viewportWidth: number,
  intent: {
    toggle?: 'left' | 'right';
    currentLeft: boolean;
    targetRightDrawer: RightDrawerKind;
  },
): { leftOpen: boolean; rightDrawer: RightDrawerKind; canvasWidth: number; compactToolbar: boolean } {
  let left = intent.currentLeft;
  let rightDrawer = intent.targetRightDrawer;
  if (intent.toggle === 'left') left = !left;

  const activeLeftW = left ? LEFT_PANEL_WIDTH : 0;
  const activeRightW = getRightDrawerWidth(rightDrawer);

  if (viewportWidth - activeLeftW - activeRightW < MIN_CANVAS_WIDTH) {
    if (intent.toggle === 'right' && rightDrawer !== 'none') {
      left = false;
    } else if (intent.toggle === 'left' && left) {
      rightDrawer = 'none';
    } else {
      rightDrawer = 'none';
      if (viewportWidth - (left ? LEFT_PANEL_WIDTH : 0) < MIN_CANVAS_WIDTH) {
        left = false;
      }
    }
  }

  const finalCanvasW = viewportWidth - (left ? LEFT_PANEL_WIDTH : 0) - getRightDrawerWidth(rightDrawer);
  return {
    leftOpen: left,
    rightDrawer,
    canvasWidth: Math.max(MIN_CANVAS_WIDTH, finalCanvasW),
    compactToolbar: viewportWidth <= 1366,
  };
}

interface WorkbenchState {
  viewportWidth: number;
  leftOpen: boolean;
  leftTab: LeftTab;
  rightDrawer: RightDrawerKind;
  aiPanelMode: AiPanelMode;
  lastOpenAiMode: 'floating' | 'docked';
  aiDockWidth: number;
  importMenuOpen: boolean;
  exportMenuOpen: boolean;
  prePresenterPanels: { leftOpen: boolean; rightDrawer: RightDrawerKind; aiPanelMode: AiPanelMode } | null;
  compactToolbar: boolean;
  theme: 'light' | 'dark';
  canvasPageConfig: CanvasPageConfig;
  activeModal: ActiveModalKind;
  commandPaletteOpen: boolean;
  findBarOpen: boolean;
  perfHudOpen: boolean;
  pendingAiPrompt: string | null;
  wheelMode: CanvasWheelMode;
  toolLocked: boolean;
  toasts: ToastItem[];
  aiPreferredMode: 'auto' | 'offline' | 'byok';
  followingPeerId: string | null;
  commentPinMode: boolean;
  focusedCommentId: string | null;
  starredDocIds: string[];

  setViewportWidth: (width: number) => void;
  setLeftOpen: (open: boolean) => void;
  toggleLeft: () => void;
  openLeftTab: (tab: LeftTab) => void;
  setRightDrawer: (drawer: RightDrawerKind) => void;
  toggleRightDrawer: (drawer: Exclude<RightDrawerKind, 'none'>) => void;
  setAiPanelMode: (mode: AiPanelMode) => void;
  setAiDockWidth: (width: number) => void;
  openAiPanel: (preferredMode?: 'floating' | 'docked') => void;
  toggleAiPanel: () => void;
  toggleAiDock: () => void;
  setImportMenuOpen: (open: boolean) => void;
  setExportMenuOpen: (open: boolean) => void;
  snapshotPrePresenterPanels: () => void;
  restorePrePresenterPanels: () => void;
  setTheme: (theme: 'light' | 'dark') => void;
  toggleTheme: () => void;
  loadCanvasPageConfig: (docId: string) => CanvasPageConfig;
  updateCanvasPageConfig: (patch: Partial<CanvasPageConfig>, docId?: string) => void;
  setActiveModal: (modal: ActiveModalKind) => void;
  setCommandPaletteOpen: (open: boolean) => void;
  setFindBarOpen: (open: boolean) => void;
  togglePerfHud: () => void;
  setPendingAiPrompt: (prompt: string | null) => void;
  setWheelMode: (mode: CanvasWheelMode) => void;
  setToolLocked: (locked: boolean) => void;
  toggleToolLocked: () => void;
  setAiPreferredMode: (mode: 'auto' | 'offline' | 'byok') => void;
  setFollowingPeerId: (id: string | null) => void;
  setCommentPinMode: (on: boolean) => void;
  setFocusedCommentId: (id: string | null) => void;
  toggleStarredDoc: (docId: string) => void;
  pushToast: (toast: Omit<ToastItem, 'id'>) => void;
  dismissToast: (id: string) => void;
}

const THEME_STORAGE_KEY = 'dfg_theme';
const WHEEL_MODE_STORAGE_KEY = 'dfg_wheel_mode';
const CANVAS_CFG_PREFIX = 'dfg_canvas_cfg_';
const STARRED_DOCS_STORAGE_KEY = 'dfg_starred_docs';
const AI_DOCK_WIDTH_STORAGE_KEY = 'dfg.aiDockWidth';

function loadInitialWheelMode(): CanvasWheelMode {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      const saved = window.localStorage.getItem(WHEEL_MODE_STORAGE_KEY);
      if (saved === 'trackpad' || saved === 'mouse') {
        return saved;
      }
    }
  } catch {
    // ignore storage errors
  }
  return 'mouse';
}

function readStoredAiDockWidth(): number {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      const raw = window.localStorage.getItem(AI_DOCK_WIDTH_STORAGE_KEY);
      if (raw) return Number(raw);
    }
  } catch {
    // ignore storage errors
  }
  return DEFAULT_AI_DOCK_WIDTH;
}

function writeStoredAiDockWidth(width: number): void {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      window.localStorage.setItem(AI_DOCK_WIDTH_STORAGE_KEY, String(width));
    }
  } catch {
    // ignore storage errors
  }
}

function readStoredStarredDocs(): string[] {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      const raw = window.localStorage.getItem(STARRED_DOCS_STORAGE_KEY);
      if (raw) {
        const parsed = JSON.parse(raw);
        if (Array.isArray(parsed)) {
          return Array.from(
            new Set(parsed.filter((v): v is string => typeof v === 'string' && v.trim().length > 0)),
          );
        }
      }
    }
  } catch {
    // ignore storage errors
  }
  return [];
}

function writeStoredStarredDocs(ids: string[]): void {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      window.localStorage.setItem(STARRED_DOCS_STORAGE_KEY, JSON.stringify(ids));
    }
  } catch {
    // ignore storage errors
  }
}

function readStoredCanvasConfig(docId: string): CanvasPageConfig {
  try {
    if (typeof window !== 'undefined' && window.localStorage && docId) {
      const raw = window.localStorage.getItem(`${CANVAS_CFG_PREFIX}${docId}`);
      if (raw) {
        const parsed = JSON.parse(raw) as Partial<CanvasPageConfig>;
        return {
          sizeMode: parsed.sizeMode === 'paged' ? 'paged' : 'infinite',
          pageWidth: Number.isFinite(parsed.pageWidth) ? Math.max(320, Math.min(8192, Number(parsed.pageWidth))) : DEFAULT_CANVAS_PAGE_CONFIG.pageWidth,
          pageHeight: Number.isFinite(parsed.pageHeight) ? Math.max(240, Math.min(8192, Number(parsed.pageHeight))) : DEFAULT_CANVAS_PAGE_CONFIG.pageHeight,
          backgroundColor: typeof parsed.backgroundColor === 'string' ? parsed.backgroundColor : '',
          gridStyle: parsed.gridStyle === 'grid' || parsed.gridStyle === 'none' ? parsed.gridStyle : 'dots',
          gridSize: Number.isFinite(parsed.gridSize) ? Math.max(8, Math.min(64, Number(parsed.gridSize))) : DEFAULT_CANVAS_PAGE_CONFIG.gridSize,
          snapToGrid: Boolean(parsed.snapToGrid),
        };
      }
    }
  } catch {
    // ignore storage errors
  }
  return { ...DEFAULT_CANVAS_PAGE_CONFIG };
}

function writeStoredCanvasConfig(docId: string, cfg: CanvasPageConfig): void {
  try {
    if (typeof window !== 'undefined' && window.localStorage && docId) {
      window.localStorage.setItem(`${CANVAS_CFG_PREFIX}${docId}`, JSON.stringify(cfg));
    }
  } catch {
    // ignore storage errors
  }
}

function loadInitialTheme(): 'light' | 'dark' {
  let theme: 'light' | 'dark' = 'light';
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      const saved = window.localStorage.getItem(THEME_STORAGE_KEY);
      if (saved === 'dark' || saved === 'light') {
        theme = saved;
      }
    }
  } catch {
    // ignore storage restrictions
  }
  if (typeof document !== 'undefined') {
    document.documentElement.classList.toggle('dark', theme === 'dark');
  }
  return theme;
}

let toastSeq = 0;
const toastTimers = new Map<string, ReturnType<typeof setTimeout>>();

function toastDedupeKey(toast: Pick<ToastItem, 'kind' | 'title' | 'description'>): string {
  return `${toast.kind}|${toast.title}|${toast.description ?? ''}`;
}

function initialViewportWidth(): number {
  return typeof window !== 'undefined' ? window.innerWidth : 1440;
}

export const useWorkbenchStore = create<WorkbenchState>((set, get) => {
  const vw = initialViewportWidth();
  const initialTheme = loadInitialTheme();
  const initialLayout = resolveWorkbenchLayout(vw, {
    currentLeft: true,
    targetRightDrawer: vw >= 1360 ? 'inspector' : 'none',
  });

  return {
    viewportWidth: vw,
    leftOpen: initialLayout.leftOpen,
    leftTab: 'elements',
    rightDrawer: initialLayout.rightDrawer,
    aiPanelMode: 'closed',
    lastOpenAiMode: 'floating',
    aiDockWidth: clampAiDockWidth(readStoredAiDockWidth(), {
      viewportWidth: vw,
      leftOpen: false,
      rightDrawer: 'none',
    }),
    importMenuOpen: false,
    exportMenuOpen: false,
    prePresenterPanels: null,
    compactToolbar: initialLayout.compactToolbar,
    theme: initialTheme,
    canvasPageConfig: { ...DEFAULT_CANVAS_PAGE_CONFIG },
    activeModal: 'none',
    commandPaletteOpen: false,
    findBarOpen: false,
    perfHudOpen: false,
    pendingAiPrompt: null,
    wheelMode: loadInitialWheelMode(),
    toolLocked: false,
    toasts: [],
    aiPreferredMode: 'auto',
    followingPeerId: null,
    commentPinMode: false,
    focusedCommentId: null,
    starredDocIds: readStoredStarredDocs(),

    setViewportWidth: (width) => {
      const st = get();
      const docked = st.aiPanelMode === 'docked';
      // Shrinking squeezes the docked panel first (against the panels currently open beside it);
      // the layout solver then collapses side panels if the canvas still does not fit.
      const aiDockWidth =
        width < st.viewportWidth
          ? clampAiDockWidth(st.aiDockWidth, {
              viewportWidth: width,
              leftOpen: docked && st.leftOpen,
              rightDrawer: docked ? st.rightDrawer : 'none',
            })
          : st.aiDockWidth;
      const dockedAiW = docked ? aiDockWidth : 0;
      const next = resolveWorkbenchLayout(Math.max(MIN_CANVAS_WIDTH, width - dockedAiW), {
        currentLeft: st.leftOpen,
        targetRightDrawer: st.rightDrawer,
      });
      set({
        viewportWidth: width,
        aiDockWidth,
        leftOpen: next.leftOpen,
        rightDrawer: next.rightDrawer,
        compactToolbar: width <= 1366,
      });
    },

    setAiDockWidth: (width) => {
      const st = get();
      const capped = clampAiDockWidth(width, {
        viewportWidth: st.viewportWidth,
        leftOpen: st.leftOpen,
        rightDrawer: st.rightDrawer,
      });
      // A dock already wider than the cap (docked beside open panels) must not snap down when the
      // user drags it wider; it can only shrink until it is back within the cap.
      const aiDockWidth =
        width > capped && st.aiDockWidth > capped ? Math.min(st.aiDockWidth, Math.round(width)) : capped;
      writeStoredAiDockWidth(aiDockWidth);
      if (aiDockWidth !== st.aiDockWidth) set({ aiDockWidth });
    },

    setLeftOpen: (leftOpen) => set({ leftOpen }),

    toggleLeft: () => {
      const st = get();
      const dockedAiW = st.aiPanelMode === 'docked' ? st.aiDockWidth : 0;
      const next = resolveWorkbenchLayout(Math.max(MIN_CANVAS_WIDTH, st.viewportWidth - dockedAiW), {
        toggle: 'left',
        currentLeft: st.leftOpen,
        targetRightDrawer: st.rightDrawer,
      });
      set({ leftOpen: next.leftOpen, rightDrawer: next.rightDrawer });
    },

    openLeftTab: (tab) => {
      const st = get();
      const dockedAiW = st.aiPanelMode === 'docked' ? st.aiDockWidth : 0;
      const next = resolveWorkbenchLayout(Math.max(MIN_CANVAS_WIDTH, st.viewportWidth - dockedAiW), {
        toggle: st.leftOpen ? undefined : 'left',
        currentLeft: st.leftOpen,
        targetRightDrawer: st.rightDrawer,
      });
      set({ leftOpen: true, leftTab: tab, rightDrawer: next.rightDrawer });
    },

    setRightDrawer: (drawer) => {
      if (drawer === 'ai') {
        get().openAiPanel();
        return;
      }
      if (drawer === 'import') {
        get().setImportMenuOpen(true);
        return;
      }
      const st = get();
      const dockedAiW = st.aiPanelMode === 'docked' ? st.aiDockWidth : 0;
      const next = resolveWorkbenchLayout(Math.max(MIN_CANVAS_WIDTH, st.viewportWidth - dockedAiW), {
        toggle: drawer === 'none' ? undefined : 'right',
        currentLeft: st.leftOpen,
        targetRightDrawer: drawer,
      });
      set({ leftOpen: next.leftOpen, rightDrawer: next.rightDrawer });
    },

    toggleRightDrawer: (drawer) => {
      if (drawer === 'ai') {
        get().toggleAiPanel();
        return;
      }
      if (drawer === 'import') {
        get().setImportMenuOpen(!get().importMenuOpen);
        return;
      }
      const st = get();
      const target = st.rightDrawer === drawer ? 'none' : drawer;
      const dockedAiW = st.aiPanelMode === 'docked' ? st.aiDockWidth : 0;
      const next = resolveWorkbenchLayout(Math.max(MIN_CANVAS_WIDTH, st.viewportWidth - dockedAiW), {
        toggle: target === 'none' ? undefined : 'right',
        currentLeft: st.leftOpen,
        targetRightDrawer: target,
      });
      set({ leftOpen: next.leftOpen, rightDrawer: next.rightDrawer });
    },

    setAiPanelMode: (mode) => {
      const st = get();
      const nextLastOpen: 'floating' | 'docked' =
        mode === 'floating' || mode === 'docked' ? mode : st.lastOpenAiMode;
      if (mode === 'docked') {
        const leftW = st.leftOpen ? LEFT_PANEL_WIDTH : 0;
        const rightW = getRightDrawerWidth(st.rightDrawer);
        const minDockedCanvas = 480;
        if (st.viewportWidth - leftW - rightW - st.aiDockWidth < minDockedCanvas) {
          if (st.leftOpen && st.viewportWidth - rightW - st.aiDockWidth >= minDockedCanvas) {
            set({ aiPanelMode: 'docked', lastOpenAiMode: 'docked', leftOpen: false });
            return;
          }
          set({
            aiPanelMode: 'docked',
            lastOpenAiMode: 'docked',
            leftOpen: false,
            rightDrawer: 'none',
          });
          return;
        }
      }
      set({ aiPanelMode: mode, lastOpenAiMode: nextLastOpen });
    },

    openAiPanel: (preferredMode) => {
      const st = get();
      if (preferredMode) {
        get().setAiPanelMode(preferredMode);
        return;
      }
      if (st.aiPanelMode === 'closed') {
        get().setAiPanelMode(st.lastOpenAiMode || 'floating');
      }
    },

    toggleAiPanel: () => {
      const st = get();
      if (st.aiPanelMode === 'closed') {
        get().setAiPanelMode(st.lastOpenAiMode || 'floating');
      } else {
        set({ aiPanelMode: 'closed' });
      }
    },

    toggleAiDock: () => {
      const st = get();
      get().setAiPanelMode(st.aiPanelMode === 'docked' ? 'floating' : 'docked');
    },

    setImportMenuOpen: (importMenuOpen) =>
      set((s) => ({
        importMenuOpen,
        exportMenuOpen: importMenuOpen ? false : s.exportMenuOpen,
      })),

    setExportMenuOpen: (exportMenuOpen) =>
      set((s) => ({
        exportMenuOpen,
        importMenuOpen: exportMenuOpen ? false : s.importMenuOpen,
      })),

    snapshotPrePresenterPanels: () => {
      const st = get();
      if (st.prePresenterPanels !== null) return;
      set({
        prePresenterPanels: {
          leftOpen: st.leftOpen,
          rightDrawer: st.rightDrawer,
          aiPanelMode: st.aiPanelMode,
        },
        aiPanelMode: 'closed',
        importMenuOpen: false,
        exportMenuOpen: false,
      });
    },

    restorePrePresenterPanels: () => {
      const st = get();
      if (!st.prePresenterPanels) return;
      const snap = st.prePresenterPanels;
      const next = resolveWorkbenchLayout(st.viewportWidth, {
        currentLeft: snap.leftOpen,
        targetRightDrawer: snap.rightDrawer,
      });
      set({
        leftOpen: next.leftOpen,
        rightDrawer: next.rightDrawer,
        aiPanelMode: snap.aiPanelMode,
        prePresenterPanels: null,
      });
    },

    setTheme: (theme) => {
      if (typeof document !== 'undefined') {
        document.documentElement.classList.toggle('dark', theme === 'dark');
      }
      try {
        if (typeof window !== 'undefined' && window.localStorage) {
          window.localStorage.setItem(THEME_STORAGE_KEY, theme);
        }
      } catch {
        // ignore storage restrictions
      }
      set({ theme });
    },

    toggleTheme: () => {
      const next = get().theme === 'dark' ? 'light' : 'dark';
      get().setTheme(next);
    },

    loadCanvasPageConfig: (docId) => {
      const cfg = readStoredCanvasConfig(docId);
      set({ canvasPageConfig: cfg });
      return cfg;
    },

    updateCanvasPageConfig: (patch, docId) => {
      const cur = get().canvasPageConfig;
      const next: CanvasPageConfig = {
        ...cur,
        ...patch,
        pageWidth:
          patch.pageWidth !== undefined
            ? Math.max(320, Math.min(8192, Math.round(patch.pageWidth) || cur.pageWidth))
            : cur.pageWidth,
        pageHeight:
          patch.pageHeight !== undefined
            ? Math.max(240, Math.min(8192, Math.round(patch.pageHeight) || cur.pageHeight))
            : cur.pageHeight,
        gridSize:
          patch.gridSize !== undefined
            ? Math.max(8, Math.min(64, Math.round(patch.gridSize) || cur.gridSize))
            : cur.gridSize,
      };
      if (docId) writeStoredCanvasConfig(docId, next);
      set({ canvasPageConfig: next });
    },

    setActiveModal: (activeModal) => set({ activeModal }),

    setCommandPaletteOpen: (commandPaletteOpen) => set({ commandPaletteOpen }),

    setFindBarOpen: (findBarOpen) => set({ findBarOpen }),

    togglePerfHud: () => {
      if (!isPerfDebugEnabled()) return;
      set((s) => ({ perfHudOpen: !s.perfHudOpen }));
    },

    setPendingAiPrompt: (pendingAiPrompt) => set({ pendingAiPrompt }),

    setWheelMode: (wheelMode) => {
      try {
        if (typeof window !== 'undefined' && window.localStorage) {
          window.localStorage.setItem(WHEEL_MODE_STORAGE_KEY, wheelMode);
        }
      } catch {
        // ignore storage errors
      }
      set({ wheelMode });
    },

    setToolLocked: (toolLocked) => set({ toolLocked }),

    toggleToolLocked: () => set((s) => ({ toolLocked: !s.toolLocked })),

    setAiPreferredMode: (aiPreferredMode) => set({ aiPreferredMode }),

    setFollowingPeerId: (followingPeerId) => set({ followingPeerId }),

    setCommentPinMode: (commentPinMode) => set({ commentPinMode }),

    setFocusedCommentId: (focusedCommentId) => set({ focusedCommentId }),

    toggleStarredDoc: (docId) => {
      if (!docId) return;
      const cur = get().starredDocIds;
      const exists = cur.includes(docId);
      const next = exists ? cur.filter((id) => id !== docId) : [docId, ...cur];
      writeStoredStarredDocs(next);
      set({ starredDocIds: next });
    },

    pushToast: (toast) => {
      const key = toastDedupeKey(toast);
      const existing = get().toasts.find((t) => toastDedupeKey(t) === key);
      if (existing) {
        const oldTimer = toastTimers.get(existing.id);
        if (oldTimer) clearTimeout(oldTimer);
        set((s) => ({
          toasts: s.toasts.map((t) => (t.id === existing.id ? { ...toast, id: existing.id } : t)),
        }));
        toastTimers.set(
          existing.id,
          setTimeout(() => {
            toastTimers.delete(existing.id);
            get().dismissToast(existing.id);
          }, 4200),
        );
        return;
      }

      const id = `t_${++toastSeq}`;
      set((s) => {
        const dropped = s.toasts.length >= 4 ? s.toasts.slice(0, s.toasts.length - 3) : [];
        for (const d of dropped) {
          const dt = toastTimers.get(d.id);
          if (dt) {
            clearTimeout(dt);
            toastTimers.delete(d.id);
          }
        }
        return { toasts: [...s.toasts.slice(-3), { ...toast, id }] };
      });
      toastTimers.set(
        id,
        setTimeout(() => {
          toastTimers.delete(id);
          get().dismissToast(id);
        }, 4200),
      );
    },

    dismissToast: (id) => {
      const t = toastTimers.get(id);
      if (t) {
        clearTimeout(t);
        toastTimers.delete(id);
      }
      set((s) => ({ toasts: s.toasts.filter((item) => item.id !== id) }));
    },
  };
});
