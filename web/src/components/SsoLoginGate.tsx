import React from 'react';
import { SsoLoginGate as UiSsoLoginGate } from '@tokeny/ui';
import { api, setAuthToken } from '@/lib/api.ts';
import type { AuthUser } from '@/lib/types.ts';
import { useRuntimePolicyStore } from '@/store/useRuntimePolicyStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

export interface SsoLoginGateProps {
  nextPath?: string;
  ssoEnabled?: boolean;
  canAutoLogin?: boolean;
  onLocalAuthenticated?: (user: AuthUser) => Promise<void> | void;
  onBackToHome?: () => void;
}

const SAAS_BENEFITS: string[] = [
  '架构流程图、思维导图与协作白板全功能开箱即用，内置 100+ 行业模板',
  '一句话 AI 智能构图与局部增量改图，直连云端多模型并共享 Tokeny 积分',
  '独立云端工作空间实时自动保存，支持多人同屏协作与无损 SVG / PDF 导出',
];

export const SsoLoginGate: React.FC<SsoLoginGateProps> = ({
  nextPath,
  ssoEnabled: ssoProp,
  canAutoLogin = false,
  onLocalAuthenticated,
  onBackToHome,
}) => {
  const theme = useWorkbenchStore((s) => s.theme);
  const toggleTheme = useWorkbenchStore((s) => s.toggleTheme);
  const storeSsoEnabled = useRuntimePolicyStore((s) => s.ssoEnabled);
  const providerName = useRuntimePolicyStore((s) => s.providerName) || 'Tokeny';

  const isSso = ssoProp ?? storeSsoEnabled;

  const handleSsoLogin = () => {
    // Community Edition uses local account authentication; SSO is provided via ext.Authenticator.
    void nextPath;
  };

  const handleLocalSubmit = async (payload: {
    mode: 'login' | 'register';
    email: string;
    password: string;
    displayName?: string;
  }) => {
    const res =
      payload.mode === 'register'
        ? await api.register(
            payload.email,
            payload.password,
            payload.displayName || payload.email.split('@')[0],
          )
        : await api.login(payload.email, payload.password);
    if (res.accessToken) setAuthToken(res.accessToken);
    await onLocalAuthenticated?.(res.user);
  };

  const handleQuickAutoLogin = async () => {
    const res = await api.autoLogin();
    if (res.accessToken) setAuthToken(res.accessToken);
    await onLocalAuthenticated?.(res.user);
  };

  return (
    <div className="relative flex min-h-screen w-screen items-center justify-center overflow-y-auto bg-canvas px-4 py-8 text-fg tk-dot-grid">
      <div className="w-full max-w-[780px]">
        <UiSsoLoginGate
          productName="绘界 DiagramForge"
          tagline="用一套专业级矢量画布与 AI 架构工作台，完成架构设计、思维导图与团队协作。"
          benefits={SAAS_BENEFITS}
          ssoEnabled={false && isSso}
          providerName={providerName}
          onSsoLogin={handleSsoLogin}
          onLocalSubmit={handleLocalSubmit}
          onAutoLogin={canAutoLogin ? handleQuickAutoLogin : undefined}
          onBackHome={onBackToHome}
          themeMode={theme}
          onToggleTheme={toggleTheme}
        />
      </div>
    </div>
  );
};
