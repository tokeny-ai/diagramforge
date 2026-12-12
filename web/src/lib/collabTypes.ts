import type { DocumentSummary, WorkspaceItem } from './types.ts';

/** Workspace (团队组) role. */
export type WorkspaceRole = 'owner' | 'editor' | 'viewer';

/** Direct document member role. */
export type DocumentMemberRole = 'editor' | 'viewer';

/** `GET /api/v1/workspaces` item including the collaboration fields. */
export interface CollabWorkspaceItem extends WorkspaceItem {
  myRole?: WorkspaceRole | string;
  memberCount?: number;
  docCount?: number;
}

/** Document list item including folder / sharing fields. */
export type CollabDocument = DocumentSummary & {
  thumbnailSvg?: string;
  deletedAt?: number;
  folderId?: string;
  myRole?: WorkspaceRole | string;
  sharedDirectly?: boolean;
  workspaceName?: string;
};

export interface UserSearchItem {
  id: string;
  displayName: string;
  email: string;
  avatarInitial: string;
  /** Workspace role of the user when the search was scoped to a workspace ('' = not a member). */
  memberRole?: WorkspaceRole | '' | string;
}

export interface FolderItem {
  id: string;
  workspaceId: string;
  name: string;
  position: number;
  docCount: number;
  createdAt?: number;
  updatedAt?: number;
}

export interface DocumentMemberItem {
  userId: string;
  displayName: string;
  email: string;
  role: WorkspaceRole | string;
  source: 'workspace' | 'direct';
}

export interface DocumentMembersResponse {
  items: DocumentMemberItem[];
  canManage: boolean;
}

export interface InviteLinkItem {
  id: string;
  role: DocumentMemberRole | string;
  expiresAt?: number;
  maxUses: number;
  useCount: number;
  createdAt?: number;
  createdBy?: string;
  revoked: boolean;
}

/** Returned only once, at creation: carries the plaintext token. */
export interface CreatedInviteLink extends InviteLinkItem {
  token: string;
  url: string;
}

export interface InviteLinkPreview {
  workspaceId: string;
  workspaceName: string;
  role: WorkspaceRole | string;
  inviterName: string;
  alreadyMember: boolean;
  expiresAt?: number;
}

export interface JoinInviteResult {
  workspaceId: string;
  role: WorkspaceRole | string;
  joined: boolean;
  /** The group belongs to another organization; the server switched the session cookie to it. */
  switchedTenant: boolean;
}
