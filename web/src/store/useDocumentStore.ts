import { create } from 'zustand';
import type {
  PresentationState,
  RenderStyle,
  SceneDocument,
  ToolMode,
} from '@canvas-engine/index.ts';
import type {
  AuthUser,
  DocumentSummary,
  IconMeta,
  OnlinePeerMeta,
  TemplateSummary,
  WorkspaceItem,
} from '@/lib/types.ts';
import type { SyncConnectionState } from '@/engine/wsClient.ts';

export type WorkbenchTool = ToolMode | 'group';

interface DocumentStoreState {
  bootstrapping: boolean;
  user: AuthUser | null;
  workspaces: WorkspaceItem[];
  activeWorkspaceId: string;
  documents: DocumentSummary[];
  activeDoc: DocumentSummary | null;
  activeScene: SceneDocument | null;
  docLoadNonce: number;

  // Low-frequency canvas projections (never hot 60fps coords!)
  activeTool: WorkbenchTool;
  renderStyle: RenderStyle;
  selectedIds: string[];
  canUndo: boolean;
  canRedo: boolean;
  zoomPercent: number;
  fpsEstimate: number;
  sceneVersion: number;

  // Whiteboard tool settings
  penColor: string;
  penWidth: number;
  highlighterColor: string;
  highlighterWidth: number;
  stickyColor: string;
  activeStamp: string;

  // Presenter & Collab status
  presenter: PresentationState;
  syncStatus: SyncConnectionState;
  onlinePeers: OnlinePeerMeta[];
  lastSavedAt: number | null;

  // Catalog caches (loaded on demand from backend single source)
  icons: IconMeta[];
  iconsLoaded: boolean;
  templates: TemplateSummary[];
  templatesLoaded: boolean;

  setBootstrapping: (v: boolean) => void;
  setUser: (user: AuthUser | null) => void;
  setWorkspaces: (list: WorkspaceItem[], activeId?: string) => void;
  setDocuments: (docs: DocumentSummary[]) => void;
  setActiveDocument: (doc: DocumentSummary, scene: SceneDocument) => void;
  setActiveScene: (scene: SceneDocument) => void;
  updateActiveDocTitle: (title: string) => void;

  setActiveTool: (tool: WorkbenchTool) => void;
  setRenderStyle: (style: RenderStyle) => void;
  setSelectedIds: (ids: string[]) => void;
  setHistoryState: (canUndo: boolean, canRedo: boolean) => void;
  setViewportHud: (zoomPercent: number, fpsEstimate?: number) => void;
  bumpSceneVersion: () => void;

  setPenColor: (color: string) => void;
  syncPenColorForTheme: (theme: 'light' | 'dark') => void;
  setPenWidth: (width: number) => void;
  setHighlighterColor: (color: string) => void;
  setHighlighterWidth: (width: number) => void;
  setStickyColor: (color: string) => void;
  setActiveStamp: (stamp: string) => void;

  setPresenter: (p: PresentationState) => void;
  setSyncStatus: (s: SyncConnectionState) => void;
  setOnlinePeers: (peers: OnlinePeerMeta[]) => void;
  setLastSavedAt: (ts: number) => void;

  setIcons: (icons: IconMeta[]) => void;
  setTemplates: (templates: TemplateSummary[]) => void;
}

const DEFAULT_PRESENTER: PresentationState = {
  active: false,
  state: 'idle',
  activeFrameIndex: 0,
  totalFrames: 0,
  frameTitle: '',
  overviewOpen: false,
  laserOn: false,
  frames: [],
};

function loadInitialPenColor(): string {
  try {
    if (typeof window !== 'undefined' && window.localStorage?.getItem('dfg_theme') === 'dark') {
      return '#F8FAFC';
    }
    if (typeof document !== 'undefined' && document.documentElement.classList.contains('dark')) {
      return '#F8FAFC';
    }
  } catch {
    // ignore storage errors
  }
  return '#1E293B';
}

export const useDocumentStore = create<DocumentStoreState>((set) => ({
  bootstrapping: true,
  user: null,
  workspaces: [],
  activeWorkspaceId: 'wsp_default',
  documents: [],
  activeDoc: null,
  activeScene: null,
  docLoadNonce: 0,

  activeTool: 'select',
  renderStyle: 'formal',
  selectedIds: [],
  canUndo: false,
  canRedo: false,
  zoomPercent: 100,
  fpsEstimate: 60,
  sceneVersion: 0,

  penColor: loadInitialPenColor(),
  penWidth: 3,
  highlighterColor: '#FACC15',
  highlighterWidth: 18,
  stickyColor: '#FEF3C7',
  activeStamp: '👍',

  presenter: DEFAULT_PRESENTER,
  syncStatus: 'connecting',
  onlinePeers: [],
  lastSavedAt: null,

  icons: [],
  iconsLoaded: false,
  templates: [],
  templatesLoaded: false,

  setBootstrapping: (bootstrapping) => set({ bootstrapping }),
  setUser: (user) => set({ user }),
  setWorkspaces: (workspaces, activeId) =>
    set((s) => ({
      workspaces,
      activeWorkspaceId: activeId ?? (workspaces.find((w) => !w.linked) ?? workspaces[0])?.id ?? s.activeWorkspaceId,
    })),
  setDocuments: (documents) => set({ documents }),
  setActiveDocument: (doc, scene) =>
    set((s) => ({
      activeDoc: doc,
      activeScene: scene,
      docLoadNonce: s.docLoadNonce + 1,
      activeTool: 'select',
      renderStyle: scene.renderStyle === 'sketch' ? 'sketch' : 'formal',
      selectedIds: [],
      canUndo: false,
      canRedo: false,
      presenter: DEFAULT_PRESENTER,
      syncStatus: 'connecting',
      onlinePeers: [],
      lastSavedAt: null,
      sceneVersion: s.sceneVersion + 1,
    })),
  setActiveScene: (scene) =>
    set((s) => ({
      activeScene: scene,
      renderStyle: scene.renderStyle === 'sketch' ? 'sketch' : 'formal',
      sceneVersion: s.sceneVersion + 1,
    })),
  updateActiveDocTitle: (title) =>
    set((s) => ({
      activeDoc: s.activeDoc ? { ...s.activeDoc, title } : null,
      documents: s.documents.map((d) => (d.id === s.activeDoc?.id ? { ...d, title } : d)),
    })),

  setActiveTool: (activeTool) => set({ activeTool }),
  setRenderStyle: (renderStyle) => set({ renderStyle }),
  setSelectedIds: (selectedIds) => set({ selectedIds }),
  setHistoryState: (canUndo, canRedo) => set({ canUndo, canRedo }),
  setViewportHud: (zoomPercent, fpsEstimate) =>
    set((s) => ({
      zoomPercent,
      fpsEstimate: fpsEstimate ?? s.fpsEstimate,
    })),
  bumpSceneVersion: () => set((s) => ({ sceneVersion: s.sceneVersion + 1 })),

  setPenColor: (penColor) => set({ penColor }),
  syncPenColorForTheme: (theme) =>
    set((s) => {
      const upper = s.penColor.trim().toUpperCase();
      if (theme === 'dark' && upper === '#1E293B') {
        return { penColor: '#F8FAFC' };
      }
      if (theme === 'light' && upper === '#F8FAFC') {
        return { penColor: '#1E293B' };
      }
      return s;
    }),
  setPenWidth: (penWidth) => set({ penWidth }),
  setHighlighterColor: (highlighterColor) => set({ highlighterColor }),
  setHighlighterWidth: (highlighterWidth) => set({ highlighterWidth }),
  setStickyColor: (stickyColor) => set({ stickyColor }),
  setActiveStamp: (activeStamp) => set({ activeStamp }),

  setPresenter: (presenter) => set({ presenter }),
  setSyncStatus: (syncStatus) => set({ syncStatus }),
  setOnlinePeers: (onlinePeers) => set({ onlinePeers }),
  setLastSavedAt: (lastSavedAt) => set({ lastSavedAt }),

  setIcons: (icons) => set({ icons, iconsLoaded: true }),
  setTemplates: (templates) => set({ templates, templatesLoaded: true }),
}));
