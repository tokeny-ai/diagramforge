import { api, setAuthToken } from './api.ts';
import { isPersonalWorkspace } from './collabUtils.ts';
import type { WorkspaceItem } from './types.ts';

// A Tokeny account works in several organizations (its own plus every one whose team group it joined).
// The session covers one organization at a time, so opening a group elsewhere switches the session and
// reloads the app into that group.

const PENDING_KEY = 'dfg_pending_workspace';
const LAST_WS_PREFIX = 'dfg_last_ws_';

export interface PendingWorkspace {
  id: string;
  notice?: string;
}

/** Remembers the active workspace per tenant across page reloads. */
export function rememberLastWorkspace(tenantId: string, workspaceId: string): void {
  if (!tenantId || !workspaceId) return;
  try {
    sessionStorage.setItem(LAST_WS_PREFIX + tenantId, workspaceId);
  } catch {
    // ignore storage errors
  }
}

/** Returns the last selected workspace ID for `tenantId` in this browser session, if any. */
export function getRememberedWorkspace(tenantId: string): string | null {
  if (!tenantId) return null;
  try {
    return sessionStorage.getItem(LAST_WS_PREFIX + tenantId);
  } catch {
    return null;
  }
}

/** Reloads the app into `workspaceId` after the server switched the session cookie to its organization. */
export function enterSwitchedTenant(workspaceId: string, notice?: string): void {
  setAuthToken(null);
  try {
    sessionStorage.setItem(PENDING_KEY, JSON.stringify({ id: workspaceId, notice } satisfies PendingWorkspace));
  } catch {
    // Without storage the app opens the organization's first group instead.
  }
  window.location.assign('/workspace');
}

/** Switches the session to the organization owning a linked workspace and opens it. */
export async function openLinkedWorkspace(ws: WorkspaceItem): Promise<void> {
  await api.switchTenant(ws.tenantId);
  const label = isPersonalWorkspace(ws)
    ? '已切换至「个人空间」'
    : `已切换至团队「${ws.name}」`;
  enterSwitchedTenant(ws.id, label);
}

/** The group to open after a tenant switch (read once). */
export function takePendingWorkspace(): PendingWorkspace | null {
  try {
    const raw = sessionStorage.getItem(PENDING_KEY);
    sessionStorage.removeItem(PENDING_KEY);
    const parsed = raw ? (JSON.parse(raw) as Partial<PendingWorkspace>) : null;
    return parsed && typeof parsed.id === 'string' ? { id: parsed.id, notice: parsed.notice } : null;
  } catch {
    return null;
  }
}
