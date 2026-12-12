import React, { useEffect, useState } from 'react';
import { Check, Loader2, Search, UserPlus } from 'lucide-react';
import { Avatar, Badge, Button, Input } from '@tokeny/ui';
import { SelectDropdown } from '@/components/ui/SelectDropdown.tsx';
import { collabApi } from '@/lib/collabApi.ts';
import type { UserSearchItem } from '@/lib/collabTypes.ts';

export const USER_SEARCH_DEBOUNCE_MS = 300;

export interface UserSearchAddProps<R extends string> {
  /** Scopes the search so each hit reports its team group role (`memberRole`). */
  workspaceId?: string;
  roleOptions: ReadonlyArray<{ value: R; label: string }>;
  defaultRole: R;
  /** Non-null when the user already has access; shown as a badge and disables adding. */
  membershipLabel: (user: UserSearchItem) => string | null;
  onAdd: (user: UserSearchItem, role: R) => Promise<void>;
  placeholder?: string;
  testId?: string;
}

export function UserSearchAdd<R extends string>({
  workspaceId,
  roleOptions,
  defaultRole,
  membershipLabel,
  onAdd,
  placeholder = '搜索姓名或邮箱',
  testId,
}: UserSearchAddProps<R>): React.ReactElement {
  const [query, setQuery] = useState('');
  const [role, setRole] = useState<R>(defaultRole);
  const [results, setResults] = useState<UserSearchItem[]>([]);
  const [searching, setSearching] = useState(false);
  const [searchError, setSearchError] = useState('');
  const [addingId, setAddingId] = useState<string | null>(null);
  const [addedIds, setAddedIds] = useState<string[]>([]);

  const q = query.trim();
  useEffect(() => {
    if (!q) {
      setResults([]);
      setSearching(false);
      setSearchError('');
      return;
    }
    const ctrl = new AbortController();
    setSearching(true);
    const timer = window.setTimeout(() => {
      collabApi
        .searchUsers(q, { workspaceId, signal: ctrl.signal })
        .then((list) => {
          setResults(list);
          setSearchError('');
        })
        .catch((err: unknown) => {
          if (ctrl.signal.aborted) return;
          setResults([]);
          setSearchError(err instanceof Error ? err.message : '搜索失败，请稍后重试');
        })
        .finally(() => {
          if (!ctrl.signal.aborted) setSearching(false);
        });
    }, USER_SEARCH_DEBOUNCE_MS);
    return () => {
      window.clearTimeout(timer);
      ctrl.abort();
    };
  }, [q, workspaceId]);

  const add = async (u: UserSearchItem) => {
    if (addingId) return;
    setAddingId(u.id);
    try {
      await onAdd(u, role);
      setAddedIds((prev) => [...prev, u.id]);
    } catch {
      // caller reports the error via toast
    } finally {
      setAddingId(null);
    }
  };

  return (
    <div data-testid={testId} className="space-y-2">
      <div className="flex items-center gap-2">
        <Input
          size="md"
          clearable
          wrapperClassName="min-w-0 flex-1"
          leadingIcon={<Search className="h-3.5 w-3.5" />}
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          onClear={() => setQuery('')}
          placeholder={placeholder}
          aria-label="搜索用户"
        />
        <SelectDropdown<R>
          aria-label="授予角色"
          size="md"
          variant="default"
          align="right"
          minMenuWidth={120}
          value={role}
          options={roleOptions}
          onChange={setRole}
        />
      </div>

      {q && (
        <div className="max-h-56 overflow-y-auto rounded-xl border border-line bg-surface">
          {searching && results.length === 0 ? (
            <div className="flex items-center justify-center gap-2 py-4 text-[11px] text-fg-muted">
              <Loader2 className="h-3.5 w-3.5 animate-spin text-brand" />
              正在搜索...
            </div>
          ) : searchError ? (
            <div className="py-4 text-center text-[11px] text-rose-500">{searchError}</div>
          ) : results.length === 0 ? (
            <div className="py-4 text-center text-[11px] text-fg-muted">未找到匹配的用户</div>
          ) : (
            <ul className="divide-y divide-line">
              {results.map((u) => {
                const existing = addedIds.includes(u.id) ? '已添加' : membershipLabel(u);
                return (
                  <li key={u.id} className="flex items-center gap-2.5 px-3 py-2">
                    <Avatar name={u.displayName || u.email || u.avatarInitial} size="sm" />
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-xs font-medium text-fg">
                        {u.displayName || u.email}
                      </div>
                      {u.email && (
                        <div className="truncate text-[11px] text-fg-muted">{u.email}</div>
                      )}
                    </div>
                    {existing ? (
                      <Badge size="sm" tone="neutral" icon={<Check className="h-3 w-3" />}>
                        {existing}
                      </Badge>
                    ) : (
                      <Button
                        variant="primary"
                        size="sm"
                        loading={addingId === u.id}
                        disabled={addingId !== null}
                        leadingIcon={<UserPlus className="h-3 w-3" />}
                        onClick={() => void add(u)}
                      >
                        添加
                      </Button>
                    )}
                  </li>
                );
              })}
            </ul>
          )}
        </div>
      )}
    </div>
  );
}
