import { ApiError, getAuthToken, notifyQuotaExceeded } from './api.ts';
import type {
  CollabDocument,
  CollabWorkspaceItem,
  CreatedInviteLink,
  DocumentMemberItem,
  DocumentMemberRole,
  DocumentMembersResponse,
  FolderItem,
  InviteLinkItem,
  InviteLinkPreview,
  JoinInviteResult,
  UserSearchItem,
  WorkspaceRole,
} from './collabTypes.ts';

// Same transport conventions as lib/api.ts: cookie credentials, optional bearer token,
// `{ok, data}` envelope and `{error:{code,message,details}}` failures mapped to ApiError.
async function request<T>(url: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body !== undefined && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  const tok = getAuthToken();
  if (tok && !headers.has('Authorization')) headers.set('Authorization', `Bearer ${tok}`);

  const resp = await fetch(url, { credentials: 'include', ...init, headers });
  const text = await resp.text();
  let parsed: unknown = null;
  if (text) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = null;
    }
  }
  const env = (parsed && typeof parsed === 'object' ? parsed : {}) as Record<string, unknown>;
  const errObj =
    env.error && typeof env.error === 'object' ? (env.error as Record<string, unknown>) : null;

  if (!resp.ok) {
    const code =
      (errObj && typeof errObj.code === 'string' && errObj.code) ||
      (typeof env.code === 'string' && env.code) ||
      `HTTP_${resp.status}`;
    const message =
      (errObj && typeof errObj.message === 'string' && errObj.message) ||
      (typeof env.error === 'string' && env.error) ||
      (typeof env.message === 'string' && env.message) ||
      resp.statusText ||
      'Request failed';
    const details =
      errObj && errObj.details && typeof errObj.details === 'object'
        ? (errObj.details as Record<string, unknown>)
        : undefined;
    notifyQuotaExceeded(resp.status, code, message, details);
    throw new ApiError(resp.status, code, message, details);
  }

  if ('ok' in env) {
    if (env.ok === false) {
      throw new ApiError(
        resp.status,
        (errObj && typeof errObj.code === 'string' && errObj.code) || 'DFG_API_ERROR',
        (errObj && typeof errObj.message === 'string' && errObj.message) || 'API returned ok=false',
        errObj?.details as Record<string, unknown> | undefined,
      );
    }
    return (env.data !== undefined ? env.data : parsed) as T;
  }
  return parsed as T;
}

function items(data: unknown): Record<string, unknown>[] {
  const list: unknown[] = Array.isArray(data)
    ? data
    : data && typeof data === 'object' && 'items' in data && Array.isArray(data.items)
      ? data.items
      : [];
  return list.filter((v): v is Record<string, unknown> => Boolean(v) && typeof v === 'object');
}

const str = (v: unknown, fallback = ''): string => (typeof v === 'string' ? v : fallback);
const num = (v: unknown): number | undefined =>
  typeof v === 'number' && Number.isFinite(v) ? v : undefined;

function toFolder(raw: Record<string, unknown>): FolderItem {
  return {
    id: str(raw.id),
    workspaceId: str(raw.workspaceId ?? raw.workspace_id),
    name: str(raw.name),
    position: num(raw.position) ?? 0,
    docCount: num(raw.docCount ?? raw.doc_count) ?? 0,
    createdAt: num(raw.createdAt ?? raw.created_at),
    updatedAt: num(raw.updatedAt ?? raw.updated_at),
  };
}

function toInviteLink(raw: Record<string, unknown>): InviteLinkItem {
  return {
    id: str(raw.id),
    role: str(raw.role, 'viewer'),
    expiresAt: num(raw.expiresAt),
    maxUses: num(raw.maxUses) ?? 0,
    useCount: num(raw.useCount) ?? 0,
    createdAt: num(raw.createdAt),
    createdBy: typeof raw.createdBy === 'string' ? raw.createdBy : undefined,
    revoked: raw.revoked === true,
  };
}

function toCollabDocument(raw: Record<string, unknown>): CollabDocument {
  const thumb = raw.thumbnailSvg ?? raw.thumbnail_svg;
  const folderId = raw.folderId ?? raw.folder_id;
  return {
    ...(raw as unknown as CollabDocument),
    id: str(raw.id),
    tenantId: str(raw.tenantId ?? raw.tenant_id, 'tnt_default'),
    workspaceId: str(raw.workspaceId ?? raw.workspace_id),
    title: str(raw.title, '未命名架构图'),
    renderStyle: (raw.renderStyle ?? raw.render_style) === 'sketch' ? 'sketch' : 'formal',
    elementCount: num(raw.elementCount ?? raw.element_count),
    frameCount: num(raw.frameCount ?? raw.frame_count),
    updatedAt: num(raw.updatedAt ?? raw.updated_at),
    createdAt: num(raw.createdAt ?? raw.created_at),
    thumbnailSvg: typeof thumb === 'string' && thumb.trim() ? thumb : undefined,
    folderId: typeof folderId === 'string' ? folderId : '',
    myRole: str(raw.myRole),
    sharedDirectly: raw.sharedDirectly === true,
    workspaceName: str(raw.workspaceName),
  };
}

function toDocMember(raw: Record<string, unknown>): DocumentMemberItem {
  return {
    userId: str(raw.userId ?? raw.id),
    displayName: str(raw.displayName),
    email: str(raw.email),
    role: str(raw.role, 'viewer'),
    source: raw.source === 'direct' ? 'direct' : 'workspace',
  };
}

export const collabApi = {
  // ── Users ──────────────────────────────────────────────────────────────────
  async searchUsers(
    q: string,
    opts: { workspaceId?: string; limit?: number; signal?: AbortSignal } = {},
  ): Promise<UserSearchItem[]> {
    const sp = new URLSearchParams({ q, limit: String(opts.limit ?? 20) });
    if (opts.workspaceId) sp.set('workspaceId', opts.workspaceId);
    const data = await request<unknown>(`/api/v1/users/search?${sp.toString()}`, {
      signal: opts.signal,
    });
    return items(data).map((u) => {
      const displayName = str(u.displayName);
      const email = str(u.email);
      return {
        id: str(u.id),
        displayName,
        email,
        avatarInitial: str(u.avatarInitial) || (displayName || email || '?').slice(0, 1).toUpperCase(),
        memberRole: typeof u.memberRole === 'string' ? u.memberRole : undefined,
      };
    });
  },

  // ── Team groups (workspaces) ───────────────────────────────────────────────
  async createWorkspace(name: string, slug: string): Promise<CollabWorkspaceItem> {
    return request<CollabWorkspaceItem>('/api/v1/workspaces', {
      method: 'POST',
      body: JSON.stringify({ name, slug }),
    });
  },

  async listWorkspaces(): Promise<CollabWorkspaceItem[]> {
    const data = await request<unknown>('/api/v1/workspaces');
    return items(data) as unknown as CollabWorkspaceItem[];
  },

  async addWorkspaceMember(wsId: string, userId: string, role: WorkspaceRole): Promise<void> {
    await request(`/api/v1/workspaces/${encodeURIComponent(wsId)}/members`, {
      method: 'POST',
      body: JSON.stringify({ userId, role }),
    });
  },

  async updateWorkspaceMemberRole(wsId: string, userId: string, role: WorkspaceRole): Promise<void> {
    await request(`/api/v1/workspaces/${encodeURIComponent(wsId)}/members/${encodeURIComponent(userId)}`, {
      method: 'PATCH',
      body: JSON.stringify({ role }),
    });
  },

  async removeWorkspaceMember(wsId: string, userId: string): Promise<void> {
    await request(`/api/v1/workspaces/${encodeURIComponent(wsId)}/members/${encodeURIComponent(userId)}`, { method: 'DELETE' });
  },

  async leaveWorkspace(wsId: string): Promise<void> {
    await request(`/api/v1/workspaces/${encodeURIComponent(wsId)}/leave`, { method: 'POST', body: '{}' });
  },

  // ── Invite links ───────────────────────────────────────────────────────────
  async createInviteLink(
    wsId: string,
    req: { role: DocumentMemberRole; expiresInHours: number; maxUses: number },
  ): Promise<CreatedInviteLink> {
    const raw = await request<Record<string, unknown>>(
      `/api/v1/workspaces/${encodeURIComponent(wsId)}/invite-links`,
      { method: 'POST', body: JSON.stringify(req) },
    );
    return { ...toInviteLink(raw), token: str(raw.token), url: str(raw.url) };
  },

  async listInviteLinks(wsId: string): Promise<InviteLinkItem[]> {
    const data = await request<unknown>(`/api/v1/workspaces/${encodeURIComponent(wsId)}/invite-links`);
    return items(data).map(toInviteLink);
  },

  async revokeInviteLink(wsId: string, linkId: string): Promise<void> {
    await request(`/api/v1/workspaces/${encodeURIComponent(wsId)}/invite-links/${encodeURIComponent(linkId)}`, {
      method: 'DELETE',
    });
  },

  async getInviteLink(token: string): Promise<InviteLinkPreview> {
    const raw = await request<Record<string, unknown>>(`/api/v1/invite-links/${encodeURIComponent(token)}`);
    return {
      workspaceId: str(raw.workspaceId),
      workspaceName: str(raw.workspaceName),
      role: str(raw.role, 'viewer'),
      inviterName: str(raw.inviterName),
      alreadyMember: raw.alreadyMember === true,
      expiresAt: num(raw.expiresAt),
    };
  },

  async joinInviteLink(token: string): Promise<JoinInviteResult> {
    const raw = await request<Record<string, unknown>>(`/api/v1/invite-links/${encodeURIComponent(token)}/join`, {
      method: 'POST',
      body: '{}',
    });
    return {
      workspaceId: str(raw.workspaceId),
      role: str(raw.role, 'viewer'),
      joined: raw.joined === true,
      switchedTenant: raw.switchedTenant === true,
    };
  },

  // ── Folders ────────────────────────────────────────────────────────────────
  async listFolders(wsId: string): Promise<FolderItem[]> {
    const data = await request<unknown>(`/api/v1/workspaces/${encodeURIComponent(wsId)}/folders`);
    return items(data).map(toFolder);
  },

  async createFolder(wsId: string, name: string): Promise<FolderItem> {
    const raw = await request<Record<string, unknown>>(`/api/v1/workspaces/${encodeURIComponent(wsId)}/folders`, {
      method: 'POST',
      body: JSON.stringify({ name }),
    });
    return toFolder(raw);
  },

  async updateFolder(folderId: string, patch: { name?: string; position?: number }): Promise<FolderItem> {
    const raw = await request<Record<string, unknown>>(`/api/v1/folders/${encodeURIComponent(folderId)}`, {
      method: 'PATCH',
      body: JSON.stringify(patch),
    });
    return toFolder(raw);
  },

  async deleteFolder(folderId: string): Promise<void> {
    await request(`/api/v1/folders/${encodeURIComponent(folderId)}`, { method: 'DELETE' });
  },

  // ── Documents ──────────────────────────────────────────────────────────────
  async listSharedWithMe(): Promise<CollabDocument[]> {
    const data = await request<unknown>('/api/v1/documents?sharedWithMe=1&limit=100');
    return items(data).map(toCollabDocument);
  },

  /** `folderId: ''` removes the document from its folder. */
  async moveDocumentToFolder(docId: string, folderId: string): Promise<void> {
    await request(`/api/v1/documents/${encodeURIComponent(docId)}`, {
      method: 'PATCH',
      body: JSON.stringify({ folderId }),
    });
  },

  async listDocumentMembers(docId: string): Promise<DocumentMembersResponse> {
    const data = await request<Record<string, unknown>>(`/api/v1/documents/${encodeURIComponent(docId)}/members`);
    return { items: items(data).map(toDocMember), canManage: data?.canManage === true };
  },

  async putDocumentMember(docId: string, userId: string, role: DocumentMemberRole): Promise<void> {
    await request(`/api/v1/documents/${encodeURIComponent(docId)}/members/${encodeURIComponent(userId)}`, {
      method: 'PUT',
      body: JSON.stringify({ role }),
    });
  },

  async removeDocumentMember(docId: string, userId: string): Promise<void> {
    await request(`/api/v1/documents/${encodeURIComponent(docId)}/members/${encodeURIComponent(userId)}`, { method: 'DELETE' });
  },
};
