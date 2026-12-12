import { sanitizePreviewSvg } from '@/lib/iconPool.ts';
import type { TemplateSummary } from '@/lib/types.ts';

export type ExtendedTemplateSummary = TemplateSummary & {
  isCustom?: boolean;
  isTeam?: boolean;
  source?: string;
  tenantId?: string;
  previewSvg?: string;
  thumbnailSvg?: string;
};

export function toSafeThumbDataUrl(rawSvg?: string): string | null {
  if (!rawSvg || !rawSvg.trim()) return null;
  const trimmed = rawSvg.trim();
  if (trimmed.startsWith('data:image/svg+xml')) return trimmed;
  const res = sanitizePreviewSvg(trimmed);
  if (!res.safe || !res.svg) return null;
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(res.svg)}`;
}

export function isTeamTemplate(tpl: ExtendedTemplateSummary): boolean {
  if (tpl.isTeam || tpl.isCustom) return true;
  if (tpl.source === 'team' || tpl.source === 'custom' || tpl.source === 'tenant') return true;
  const cat = (tpl.category || '').toLowerCase();
  if (cat === 'team' || cat === 'custom') return true;
  if (typeof tpl.tenantId === 'string' && tpl.tenantId.trim().length > 0 && tpl.tenantId !== 'builtin') {
    return true;
  }
  if ((tpl.tags || []).some((tag) => tag.toLowerCase() === 'team' || tag.toLowerCase() === 'custom')) {
    return true;
  }
  const slug = (tpl.slug || '').toLowerCase();
  return (
    slug.startsWith('team_') ||
    slug.startsWith('team-') ||
    slug.startsWith('tpl_team_') ||
    slug.startsWith('custom_') ||
    slug.startsWith('tpl_custom_')
  );
}

export function getTemplatePreviewUrl(tpl: ExtendedTemplateSummary): string {
  const inlineUrl = toSafeThumbDataUrl(tpl.previewSvg || tpl.thumbnailSvg);
  if (inlineUrl) return inlineUrl;
  if (tpl.previewSvgUrl && tpl.previewSvgUrl.trim()) {
    return tpl.previewSvgUrl;
  }
  return `/api/v1/templates/${encodeURIComponent(tpl.slug)}/preview.svg`;
}

export function getTemplateTitle(tpl: TemplateSummary): string {
  return tpl.nameZh || tpl.title || tpl.name || tpl.slug;
}
