import { describe, expect, it } from 'vitest';
import type { DocumentMemberItem, FolderItem } from './collabTypes.ts';
import {
  NO_FOLDER,
  adjustFolderCounts,
  buildJoinUrl,
  canEditWorkspace,
  docMembershipOf,
  filterDocsByFolder,
  formatInviteExpiry,
  generateWorkspaceSlug,
  isPersonalWorkspace,
  myWorkspaceRole,
  workspaceDisplayName,
} from './collabUtils.ts';
import { parseAppRoute } from './router.ts';

const folder = (id: string, docCount: number): FolderItem => ({
  id,
  workspaceId: 'ws1',
  name: id,
  position: 0,
  docCount,
});

describe('join route', () => {
  it('parses /join/<token> including base64url tokens and trailing slashes', () => {
    expect(parseAppRoute('/join/abc_DEF-123', '', '')).toEqual({ page: 'join', token: 'abc_DEF-123' });
    expect(parseAppRoute('/join/tok%2D1/', '', '')).toEqual({ page: 'join', token: 'tok-1' });
  });

  it('keeps a token-less /join on the join page so it can show an error', () => {
    expect(parseAppRoute('/join', '', '')).toEqual({ page: 'join', token: '' });
  });

  it('does not treat /joined-like paths as join links', () => {
    expect(parseAppRoute('/joinery', '', '')).toEqual({ page: 'landing' });
  });

  it('parses the shared-with-me projects section', () => {
    expect(parseAppRoute('/workspace/shared', '', '')).toEqual({ page: 'projects', section: 'shared' });
  });

  it('builds the copyable join URL from origin and token', () => {
    expect(buildJoinUrl('https://df.example.com/', 'a-b_c')).toBe('https://df.example.com/join/a-b_c');
    const url = buildJoinUrl('http://localhost:5173', 'tok');
    expect(parseAppRoute(new URL(url).pathname, '', '')).toEqual({ page: 'join', token: 'tok' });
  });
});

describe('folder filtering', () => {
  const docs = [
    { id: 'a', folderId: 'f1' },
    { id: 'b', folderId: '' },
    { id: 'c' },
    { id: 'd', folderId: 'f2' },
  ];

  it('returns every document when no folder is selected', () => {
    expect(filterDocsByFolder(docs, null).map((d) => d.id)).toEqual(['a', 'b', 'c', 'd']);
  });

  it('returns only documents of the selected folder', () => {
    expect(filterDocsByFolder(docs, 'f1').map((d) => d.id)).toEqual(['a']);
  });

  it('treats empty and missing folderId as unfiled', () => {
    expect(filterDocsByFolder(docs, NO_FOLDER).map((d) => d.id)).toEqual(['b', 'c']);
  });

  it('moves one document between folder counts without going negative', () => {
    const next = adjustFolderCounts([folder('f1', 1), folder('f2', 0)], 'f1', 'f2');
    expect(next.map((f) => f.docCount)).toEqual([0, 1]);
    expect(adjustFolderCounts([folder('f1', 0)], 'f1', '').map((f) => f.docCount)).toEqual([0]);
    expect(adjustFolderCounts([folder('f1', 2)], '', 'f1').map((f) => f.docCount)).toEqual([3]);
  });
});

describe('roles and membership', () => {
  it('prefers myRole over the legacy role field and only hides edits for viewers', () => {
    expect(myWorkspaceRole({ id: 'w', tenantId: 't', name: 'n', slug: 's', role: 'owner', myRole: 'viewer' })).toBe('viewer');
    expect(myWorkspaceRole(undefined)).toBe('');
    expect(canEditWorkspace('viewer')).toBe(false);
    expect(canEditWorkspace('editor')).toBe(true);
    expect(canEditWorkspace('')).toBe(true);
  });

  it('distinguishes personal workspaces from collaborative teams', () => {
    expect(isPersonalWorkspace({ slug: 'personal' })).toBe(true);
    expect(isPersonalWorkspace({ slug: 'custom', isPersonal: true })).toBe(true);
    expect(isPersonalWorkspace({ slug: 'team-abc', isPersonal: false })).toBe(false);
    expect(isPersonalWorkspace(undefined)).toBe(false);
    expect(workspaceDisplayName({ slug: 'personal', name: '个人架构空间' })).toBe('个人空间');
    expect(workspaceDisplayName({ slug: 'team-abc', name: '核心研发团队' })).toBe('核心研发团队');
  });

  it('reports a search hit as direct member, workspace member or not a member', () => {
    const members: DocumentMemberItem[] = [
      { userId: 'u1', displayName: 'A', email: '', role: 'editor', source: 'direct' },
      { userId: 'u2', displayName: 'B', email: '', role: 'viewer', source: 'workspace' },
    ];
    expect(docMembershipOf('u1', '', members)).toBe('direct');
    expect(docMembershipOf('u2', '', members)).toBe('workspace');
    expect(docMembershipOf('u3', 'editor', members)).toBe('workspace');
    expect(docMembershipOf('u4', '', members)).toBe('');
  });
});

describe('team group helpers', () => {
  it('generates slugs accepted by the server slug rule', () => {
    const re = /^[a-z0-9][a-z0-9-]{1,46}[a-z0-9]$/;
    for (const r of [0, 0.5, 0.999999]) {
      expect(generateWorkspaceSlug(Date.UTC(2026, 11, 8), r)).toMatch(re);
    }
    expect(generateWorkspaceSlug(1, 0.1)).not.toBe(generateWorkspaceSlug(1, 0.2));
  });

  it('formats invite link expiry', () => {
    const now = 1_000_000_000;
    expect(formatInviteExpiry(undefined, now)).toBe('永久有效');
    expect(formatInviteExpiry(now - 1, now)).toBe('已过期');
    expect(formatInviteExpiry(now + 3 * 3_600_000, now)).toBe('3 小时后过期');
    expect(formatInviteExpiry(now + 7 * 86_400_000, now)).toBe('7 天后过期');
  });
});
