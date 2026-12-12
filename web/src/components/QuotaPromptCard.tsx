import React from 'react';
import { QuotaPromptCard as TokenyQuotaPromptCard } from '@tokeny/ui';
import { useRuntimePolicyStore } from '@/store/useRuntimePolicyStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

/**
 * Non-blocking SaaS / Tokeny 402 DFG_QUOTA_EXCEEDED Card (D07 §6.5.4).
 * Strictly NEVER renders when saasMode === false && ssoEnabled === false (CE zero-commercial-noise invariant).
 */
export const QuotaPromptCard: React.FC = () => {
  const saasMode = useRuntimePolicyStore((s) => s.saasMode);
  const ssoEnabled = useRuntimePolicyStore((s) => s.ssoEnabled);
  const managedAiOnly = useRuntimePolicyStore((s) => s.managedAiOnly);
  const storeRechargeUrl = useRuntimePolicyStore((s) => s.rechargeUrl);
  const aiQuota = useRuntimePolicyStore((s) => s.aiQuota);
  const quotaPrompt = useRuntimePolicyStore((s) => s.quotaPrompt);
  const setQuotaPrompt = useRuntimePolicyStore((s) => s.setQuotaPrompt);
  const openAiPanel = useWorkbenchStore((s) => s.openAiPanel);
  const setAiPreferredMode = useWorkbenchStore((s) => s.setAiPreferredMode);

  const effectiveRechargeUrl =
    quotaPrompt?.rechargeUrl || aiQuota?.rechargeUrl || storeRechargeUrl || '';
  const isTokenyCredits = Boolean(effectiveRechargeUrl) || managedAiOnly;

  const message = quotaPrompt
    ? `${quotaPrompt.message}${
        isTokenyCredits
          ? '（画布草稿与免费制图能力不受影响，充值积分或切换离线技能即可继续）'
          : '（画布草稿已完整保留，您可立即使用以下免费逃生通道继续工作）'
      }`
    : '';

  return (
    <TokenyQuotaPromptCard
      open={Boolean(quotaPrompt)}
      communityEdition={!saasMode && !ssoEnabled}
      title={isTokenyCredits ? 'Tokeny 积分余额不足' : '额度已达当前套餐上限'}
      message={message}
      rechargeUrl={effectiveRechargeUrl || undefined}
      onConfigureByok={
        quotaPrompt?.supportsByokEscape && !managedAiOnly ? () => openAiPanel() : undefined
      }
      onSwitchOffline={
        quotaPrompt?.supportsOfflineEscape
          ? () => {
              setAiPreferredMode('offline');
              openAiPanel();
            }
          : undefined
      }
      onClose={() => setQuotaPrompt(null)}
      className="absolute right-4 bottom-28 z-30"
    />
  );
};
