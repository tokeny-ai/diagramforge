import React, { useMemo } from 'react';
import { SpaceSwitcher as UiSpaceSwitcher, type WorkspaceSpaceItem } from '@tokeny/ui';
import type { CollabWorkspaceItem } from '@/lib/collabTypes.ts';
import {
  isPersonalWorkspace,
  myWorkspaceRole,
  roleLabel,
  workspaceDisplayName,
} from '@/lib/collabUtils.ts';

export interface SpaceSwitcherProps {
  workspaces: CollabWorkspaceItem[];
  activeWorkspaceId: string;
  onSelect: (workspaceId: string) => void;
  onCreateTeam: () => void;
}

/**
 * Bottom-left personal/team space switcher powered by @tokeny/ui SpaceSwitcher.
 */
export const SpaceSwitcher: React.FC<SpaceSwitcherProps> = ({
  workspaces,
  activeWorkspaceId,
  onSelect,
  onCreateTeam,
}) => {
  const spaces = useMemo<WorkspaceSpaceItem[]>(
    () =>
      workspaces.map((w) => {
        const personal = isPersonalWorkspace(w);
        const role = myWorkspaceRole(w);
        return {
          id: w.id,
          name: workspaceDisplayName(w),
          kind: personal ? 'personal' : 'team',
          roleLabel: !personal && role ? roleLabel(role) : undefined,
          memberCount: !personal ? w.memberCount : undefined,
        };
      }),
    [workspaces],
  );

  return (
    <div
      data-testid="space-switcher"
      className="border-t border-line bg-surface p-2.5"
    >
      <UiSpaceSwitcher
        spaces={spaces}
        activeId={activeWorkspaceId}
        onSelect={onSelect}
        onCreateTeam={onCreateTeam}
      />
    </div>
  );
};
