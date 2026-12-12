import { create } from 'zustand';

interface CollabStoreState {
  /** Folder selected on the projects page; new projects in that team group are created inside it. */
  projectFolder: { workspaceId: string; folderId: string } | null;
  setProjectFolder: (next: { workspaceId: string; folderId: string } | null) => void;
}

export const useCollabStore = create<CollabStoreState>((set) => ({
  projectFolder: null,
  setProjectFolder: (projectFolder) => set({ projectFolder }),
}));

/** Folder new projects of `workspaceId` should be created in ('' = none). */
export function activeProjectFolderFor(workspaceId: string): string {
  const pf = useCollabStore.getState().projectFolder;
  return pf && pf.workspaceId === workspaceId ? pf.folderId : '';
}
