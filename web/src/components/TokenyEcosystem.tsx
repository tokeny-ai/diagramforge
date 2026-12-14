import React from 'react';
import {
  AppSwitcher,
  ConnectTokenyButton,
  CreditsPill,
  DEFAULT_POINTS_PER_CREDIT,
  TOKENY_ECOSYSTEM_APPS as UI_ECOSYSTEM_APPS,
  TOKENY_MEMBERSHIP_URL,
  TOKENY_SITE_URL,
  TOKENY_SSO_URL,
  TokenyLogoMark,
  TokenyUserMenu as UiTokenyUserMenu,
  formatDisplayEmail,
  formatTokenyCredits,
  type TokenyAppItem,
} from '@tokeny/ui';
import type { AuthUser } from '@/lib/types.ts';
import { useRuntimePolicyStore } from '@/store/useRuntimePolicyStore.ts';

export {
  TOKENY_MEMBERSHIP_URL,
  TOKENY_SITE_URL,
  TOKENY_SSO_URL,
  DEFAULT_POINTS_PER_CREDIT,
  formatDisplayEmail,
  formatTokenyCredits,
  TokenyLogoMark,
};

export interface TokenyEcosystemApp extends TokenyAppItem {
  shortName: string;
  engName: string;
  footerLabel: string;
  current: boolean;
}

export const TOKENY_ECOSYSTEM_APPS: ReadonlyArray<TokenyEcosystemApp> = UI_ECOSYSTEM_APPS.map((app) => ({
  ...app,
  shortName: app.name,
  engName: app.nameEn ?? app.id,
  footerLabel: `${app.name} ${app.nameEn ?? ''}`.trim(),
  current: app.id === 'diagramforge',
}));

export interface TokenyAppSwitcherProps {
  align?: 'left' | 'right';
  className?: string;
}

export const TokenyAppSwitcher: React.FC<TokenyAppSwitcherProps> = ({
  align = 'left',
  className = '',
}) => (
  <AppSwitcher
    current="diagramforge"
    align={align === 'right' ? 'end' : 'start'}
    className={className}
  />
);

export interface TokenyCreditsCapsuleProps {
  testId?: string;
  rechargeTestId?: string;
}

export const TokenyCreditsCapsule: React.FC<TokenyCreditsCapsuleProps> = ({
  testId = 'tokeny-credits-capsule',
  rechargeTestId,
}) => {
  const ssoEnabled = useRuntimePolicyStore((s) => s.ssoEnabled);
  const saasMode = useRuntimePolicyStore((s) => s.saasMode);
  const aiQuota = useRuntimePolicyStore((s) => s.aiQuota);
  const storeRechargeUrl = useRuntimePolicyStore((s) => s.rechargeUrl);

  if (!ssoEnabled && !saasMode) return null;

  const rechargeUrl = aiQuota?.rechargeUrl || storeRechargeUrl || TOKENY_MEMBERSHIP_URL;
  const points =
    typeof aiQuota?.totalAvailablePoints === 'number'
      ? aiQuota.totalAvailablePoints
      : typeof aiQuota?.pointsBalance === 'number'
        ? aiQuota.pointsBalance
        : null;
  const pointsPerCredit =
    typeof aiQuota?.pointsPerCredit === 'number' && aiQuota.pointsPerCredit > 0
      ? aiQuota.pointsPerCredit
      : DEFAULT_POINTS_PER_CREDIT;

  return (
    <span className="inline-flex items-center gap-2">
      <ConnectTokenyButton appId="diagramforge" className="hidden lg:inline-flex" />
      <CreditsPill
        points={points}
        pointsPerCredit={pointsPerCredit}
        href={rechargeUrl}
        testId={rechargeTestId ?? testId}
      />
    </span>
  );
};

export const TokenyCreditsPill = TokenyCreditsCapsule;

export interface TokenyUserMenuProps {
  user: AuthUser | null;
  isAnonEmbedGuest?: boolean;
  onOpenAdmin?: () => void;
  onLogout?: () => Promise<void> | void;
  testId?: string;
}

export const TokenyUserMenu: React.FC<TokenyUserMenuProps> = ({
  user,
  isAnonEmbedGuest = false,
  onOpenAdmin,
  onLogout,
  testId = 'account-menu-btn',
}) => {
  const ssoEnabled = useRuntimePolicyStore((s) => s.ssoEnabled);
  const storeRechargeUrl = useRuntimePolicyStore((s) => s.rechargeUrl);
  const membershipUrl = storeRechargeUrl || TOKENY_MEMBERSHIP_URL;

  const canOpenAdmin = Boolean(
    onOpenAdmin && user && (user.role === 'owner' || user.role === 'admin'),
  );

  return (
    <UiTokenyUserMenu
      user={user}
      isGuest={isAnonEmbedGuest}
      loginHref="/workspace"
      membershipUrl={ssoEnabled ? membershipUrl : undefined}
      onOpenAdmin={canOpenAdmin ? onOpenAdmin : undefined}
      onLogout={onLogout}
      testId={testId}
    />
  );
};
