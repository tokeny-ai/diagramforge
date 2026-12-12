import type { CollabWorkspaceItem, DocumentMemberItem, FolderItem } from './collabTypes.ts';

/** Folder filter value selecting documents that are not in any folder. */
export const NO_FOLDER = 'none';

/** Drag payload MIME type for moving a project card onto a folder. */
export const DOC_DRAG_MIME = 'application/x-dfg-doc-id';

export const WORKSPACE_ROLE_LABEL: Record<string, string> = {
  owner: '管理员',
  editor: '可编辑',
  viewer: '只读',
};

export function roleLabel(role: string | undefined): string {
  return WORKSPACE_ROLE_LABEL[(role || '').toLowerCase()] ?? '成员';
}

/** Whether the workspace is the user's private personal space (not a shareable team). */
export function isPersonalWorkspace(
  ws: Pick<CollabWorkspaceItem, 'isPersonal' | 'slug'> | undefined | null,
): boolean {
  if (!ws) return false;
  return ws.isPersonal === true || (ws.slug || '').trim().toLowerCase() === 'personal';
}

/** Human-friendly display name for a space (always labels personal space cleanly). */
export function workspaceDisplayName(
  ws: Pick<CollabWorkspaceItem, 'isPersonal' | 'slug' | 'name'> | undefined | null,
): string {
  if (!ws) return '个人空间';
  if (isPersonalWorkspace(ws)) return '个人空间';
  return ws.name || '未命名团队';
}

/** The caller's role in a team group; '' when the server did not report one. */
export function myWorkspaceRole(ws: CollabWorkspaceItem | undefined): string {
  return (ws?.myRole || ws?.role || '').toLowerCase();
}

/**
 * Whether the caller may create / move / delete inside the team group. An unknown role
 * stays permissive (the server enforces the matrix); only viewers are hidden from the UI.
 */
export function canEditWorkspace(role: string): boolean {
  return role !== 'viewer';
}

/** Client-side folder filter: `null` = all, NO_FOLDER = unfiled, otherwise the folder id. */
export function filterDocsByFolder<T extends { folderId?: string }>(
  docs: readonly T[],
  folderId: string | null,
): T[] {
  if (folderId === null) return docs.slice();
  if (folderId === NO_FOLDER) return docs.filter((d) => !d.folderId);
  return docs.filter((d) => d.folderId === folderId);
}

/** Updates folder doc counts after moving one document from `fromId` to `toId` ('' = no folder). */
export function adjustFolderCounts(
  folders: readonly FolderItem[],
  fromId: string,
  toId: string,
): FolderItem[] {
  if (fromId === toId) return folders.slice();
  return folders.map((f) => {
    if (f.id === fromId) return { ...f, docCount: Math.max(0, f.docCount - 1) };
    if (f.id === toId) return { ...f, docCount: f.docCount + 1 };
    return f;
  });
}

/** Full shareable join URL for an invite link token (only known at creation time). */
export function buildJoinUrl(origin: string, token: string): string {
  return `${origin.replace(/\/+$/, '')}/join/${encodeURIComponent(token)}`;
}

export const INVITE_EXPIRY_OPTIONS = [
  { value: '24', label: '1 天' },
  { value: '168', label: '7 天' },
  { value: '720', label: '30 天' },
] as const;

export const INVITE_MAX_USES_OPTIONS = [
  { value: '0', label: '不限次数' },
  { value: '1', label: '1 次' },
  { value: '10', label: '10 次' },
  { value: '50', label: '50 次' },
] as const;

/**
 * State of a user-search hit relative to a document's member list:
 * 'direct' (单独共享), 'workspace' (团队组成员) or '' (not a member yet).
 */
export function docMembershipOf(
  userId: string,
  workspaceRole: string | undefined,
  members: readonly DocumentMemberItem[],
): 'direct' | 'workspace' | '' {
  const existing = members.find((m) => m.userId === userId);
  if (existing) return existing.source;
  return workspaceRole ? 'workspace' : '';
}

/**
 * Server-valid slug (`^[a-z0-9][a-z0-9-]{1,46}[a-z0-9]$`) for a new team group; names are
 * usually Chinese, so the slug is derived from time + randomness instead of the name.
 */
export function generateWorkspaceSlug(now = Date.now(), random = Math.random()): string {
  const suffix = Math.floor(random * 36 ** 4)
    .toString(36)
    .padStart(4, '0');
  return `team-${now.toString(36)}${suffix}`;
}

export function formatInviteExpiry(expiresAt: number | undefined, now = Date.now()): string {
  if (!expiresAt) return '永久有效';
  if (expiresAt <= now) return '已过期';
  const hours = Math.ceil((expiresAt - now) / 3_600_000);
  return hours >= 24 ? `${Math.ceil(hours / 24)} 天后过期` : `${hours} 小时后过期`;
}
