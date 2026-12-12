import { create } from 'zustand';
import type { WatermarkRenderPolicy } from '@canvas-engine/index.ts';
import { api } from '@/lib/api.ts';
import type {
  AIQuotaResponse,
  BrandingProfile,
  QuotaPromptCard,
  RuntimePolicyResponse,
  SsoConfigResponse,
} from '@/lib/types.ts';

interface RuntimePolicyState {
  loaded: boolean;
  saasMode: boolean;
  plan: 'ce' | 'free' | 'team' | 'enterprise';
  maxElementsPerDoc: number;
  maxExportScale: 1 | 2 | 3 | 4;
  autoLoginUnsafe: boolean;
  ssoEnabled: boolean;
  providerName: string;
  managedAiOnly: boolean;
  defaultAiModel: string;
  selectedAiModel: string;
  rechargeUrl: string;
  aiQuota: AIQuotaResponse | null;
  branding: BrandingProfile;
  watermark: WatermarkRenderPolicy | null;
  quotaPrompt: QuotaPromptCard | null;

  applyPolicy: (policy: RuntimePolicyResponse) => void;
  applySsoConfig: (cfg: SsoConfigResponse) => void;
  setSelectedAiModel: (model: string) => void;
  setAiQuota: (quota: AIQuotaResponse | null) => void;
  refreshAiQuota: () => Promise<AIQuotaResponse | null>;
  setWatermark: (wm: WatermarkRenderPolicy | null) => void;
  setQuotaPrompt: (prompt: QuotaPromptCard | null) => void;
  isCommercialUiEnabled: () => boolean;
}

export const useRuntimePolicyStore = create<RuntimePolicyState>((set, get) => ({
  loaded: false,
  saasMode: false,
  plan: 'ce',
  maxElementsPerDoc: 20_000,
  maxExportScale: 4,
  autoLoginUnsafe: false,
  ssoEnabled: false,
  providerName: 'Tokeny',
  managedAiOnly: false,
  defaultAiModel: 'deepseek-chat',
  selectedAiModel: '',
  rechargeUrl: '',
  aiQuota: null,
  branding: {
    productName: '绘界 DiagramForge',
    logoText: 'DiagramForge',
    accentColor: '#4F46E5',
  },
  watermark: null,
  quotaPrompt: null,

  applyPolicy: (policy) =>
    set((prev) => {
      const nextDefaultModel = policy.defaultAiModel || prev.defaultAiModel || 'deepseek-chat';
      return {
        loaded: true,
        saasMode: Boolean(policy.saasMode || policy.ssoEnabled),
        plan: policy.plan ?? 'ce',
        maxElementsPerDoc: policy.maxElementsPerDoc ?? 20_000,
        maxExportScale: policy.maxExportScale ?? 4,
        autoLoginUnsafe: Boolean(policy.autoLoginUnsafe),
        ssoEnabled: policy.ssoEnabled !== undefined ? Boolean(policy.ssoEnabled) : prev.ssoEnabled,
        providerName: policy.providerName || prev.providerName || 'Tokeny',
        managedAiOnly:
          policy.managedAiOnly !== undefined ? Boolean(policy.managedAiOnly) : prev.managedAiOnly,
        defaultAiModel: nextDefaultModel,
        selectedAiModel: prev.selectedAiModel || nextDefaultModel,
        rechargeUrl: policy.rechargeUrl ?? prev.rechargeUrl,
        branding: policy.branding ?? {
          productName: '绘界 DiagramForge',
          logoText: 'DiagramForge',
          accentColor: '#4F46E5',
        },
        watermark: policy.watermark ?? null,
      };
    }),

  applySsoConfig: (cfg) =>
    set((prev) => {
      const nextDefaultModel = cfg.defaultAiModel || prev.defaultAiModel || 'deepseek-chat';
      return {
        ssoEnabled: Boolean(cfg.ssoEnabled),
        saasMode: prev.saasMode || Boolean(cfg.ssoEnabled),
        providerName: cfg.providerName || prev.providerName || 'Tokeny',
        managedAiOnly: Boolean(cfg.managedAiOnly),
        defaultAiModel: nextDefaultModel,
        selectedAiModel: prev.selectedAiModel || nextDefaultModel,
        rechargeUrl: cfg.rechargeUrl || prev.rechargeUrl,
      };
    }),

  setSelectedAiModel: (selectedAiModel) => set({ selectedAiModel }),

  setAiQuota: (aiQuota) =>
    set((prev) => {
      if (!aiQuota || !aiQuota.enabled) {
        return { aiQuota };
      }
      const chatModels = aiQuota.models.filter(
        (m) => !/(?:embed|rerank|whisper|tts|dall-e|moderation|audio|image-gen|flux)/i.test(m.id),
      );
      const modelPool = chatModels.length > 0 ? chatModels : aiQuota.models;
      const fallbackModel = aiQuota.defaultModel || prev.defaultAiModel || 'deepseek-chat';
      const hasCurrent = modelPool.some((m) => m.id === prev.selectedAiModel);
      const hasDefault = modelPool.some((m) => m.id === fallbackModel);
      return {
        aiQuota: { ...aiQuota, models: modelPool },
        rechargeUrl: aiQuota.rechargeUrl || prev.rechargeUrl,
        defaultAiModel: fallbackModel,
        selectedAiModel: hasCurrent
          ? prev.selectedAiModel
          : hasDefault
            ? fallbackModel
            : modelPool[0]?.id || fallbackModel,
      };
    }),

  refreshAiQuota: async () => {
    try {
      const q = await api.getAIQuota();
      get().setAiQuota(q.enabled ? q : null);
      return q.enabled ? q : null;
    } catch {
      return null;
    }
  },

  setWatermark: (watermark) => set({ watermark }),

  setQuotaPrompt: (quotaPrompt) => {
    const state = get();
    // CE mode NEVER displays commercial quota popups (D07 §5.4 / §6.5.4)
    if (!state.saasMode && !state.ssoEnabled && quotaPrompt !== null) return;
    if (!quotaPrompt) {
      set({ quotaPrompt: null });
      return;
    }
    const effectiveRechargeUrl =
      quotaPrompt.rechargeUrl || state.aiQuota?.rechargeUrl || state.rechargeUrl || undefined;
    set({
      quotaPrompt: {
        ...quotaPrompt,
        rechargeUrl: effectiveRechargeUrl,
        supportsByokEscape: state.managedAiOnly ? false : quotaPrompt.supportsByokEscape,
      },
    });
  },

  isCommercialUiEnabled: () => get().saasMode === true || get().ssoEnabled === true,
}));
