import React, { useEffect, useState } from 'react';
import { PackagePlus, UploadCloud } from 'lucide-react';
import { Alert, Button, Checkbox, Dialog, Input } from '@tokeny/ui';
import { api } from '@/lib/api.ts';
import { iconBitmapPool, sanitizeSvgForBitmap } from '@/lib/iconPool.ts';
import type { IconMeta } from '@/lib/types.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

function formatByoiError(raw: string): string {
  if (raw.includes('DFG_WEB_SVG_UNSAFE_PAYLOAD')) {
    return 'SVG 包含不安全脚本或外链，已拦截';
  }
  return raw;
}

export const ByoiImportModal: React.FC = () => {
  const activeModal = useWorkbenchStore((s) => s.activeModal);
  const setActiveModal = useWorkbenchStore((s) => s.setActiveModal);
  const pushToast = useWorkbenchStore((s) => s.pushToast);
  const icons = useDocumentStore((s) => s.icons);
  const setIcons = useDocumentStore((s) => s.setIcons);

  const [packName, setPackName] = useState('自定义企业图标包');
  const [selectedFile, setSelectedFile] = useState<File | null>(null);
  const [licenseAck, setLicenseAck] = useState(true);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (activeModal === 'byoi') {
      setSelectedFile(null);
      setErrorMsg(null);
    }
  }, [activeModal]);

  const handleUpload = async () => {
    if (!selectedFile) return;
    setBusy(true);
    setErrorMsg(null);
    const baseName = packName.trim() || selectedFile.name.replace(/\.(zip|svg|xml)$/i, '') || 'custom-pack';
    const baseSlug =
      baseName
        .toLowerCase()
        .replace(/[^a-z0-9]+/g, '-')
        .replace(/^-+|-+$/g, '')
        .slice(0, 32) || 'byoi-pack';
    const uniqueSlug = `${baseSlug}-${Date.now().toString(36).slice(-5)}`;

    try {
      const isSingleSvg = selectedFile.name.toLowerCase().endsWith('.svg');
      let sanitizedSingleSvg: string | null = null;

      if (isSingleSvg) {
        const raw = await selectedFile.text();
        const check = sanitizeSvgForBitmap(raw);
        if (!check.safe) {
          setErrorMsg('SVG 包含不安全脚本或外链，已拦截');
          setBusy(false);
          return;
        }
        sanitizedSingleSvg = check.svg;
      }

      const fd = new FormData();
      fd.append('name', baseName);
      fd.append('slug', uniqueSlug);
      fd.append('licenseAcknowledged', licenseAck ? 'true' : 'false');
      fd.append('file', selectedFile);

      try {
        const res = await api.importByoiPack(fd);
        const refreshed = await api.listIcons({ limit: 500 });
        for (const ic of refreshed) {
          if (ic.svg) iconBitmapPool.registerSvg(ic.ref, ic.svg);
        }
        setIcons(refreshed);
        pushToast({
          kind: 'success',
          title: `自定义图标包「${res.name}」导入成功`,
          description: `共导入 ${res.iconCount} 个矢量图标`,
        });
        setActiveModal('none');
        return;
      } catch (uploadErr) {
        if (!isSingleSvg || !sanitizedSingleSvg) {
          throw uploadErr;
        }
        const slug =
          selectedFile.name
            .replace(/\.svg$/i, '')
            .toLowerCase()
            .replace(/[^a-z0-9_-]/g, '-') || uniqueSlug;
        const ref = `byoi:local:${slug}-${Date.now().toString(36).slice(-4)}`;
        iconBitmapPool.registerSvg(ref, sanitizedSingleSvg);
        const customIcon: IconMeta = {
          ref,
          slug,
          name: slug,
          nameZh: baseName || slug,
          category: 'byoi',
          packId: 'byoi_local',
          tags: ['byoi', 'custom'],
          svg: sanitizedSingleSvg,
          defaultWidth: 148,
          defaultHeight: 84,
        };
        setIcons([customIcon, ...icons]);
        pushToast({
          kind: 'success',
          title: '自定义 SVG 图标已导入',
          description: '已加入图元库，可直接拖拽至画布使用',
        });
        setActiveModal('none');
      }
    } catch (err) {
      setErrorMsg(
        err instanceof Error ? formatByoiError(err.message) : '导入失败，请确认 ZIP / SVG / Draw.io XML 格式正确',
      );
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={activeModal === 'byoi'}
      onOpenChange={(open) => !open && setActiveModal('none')}
      size="sm"
      title={
        <span className="inline-flex items-center gap-2">
          <PackagePlus className="h-4 w-4 text-brand" />
          <span>导入自定义图标包</span>
        </span>
      }
      description="支持上传云厂商图标 ZIP 压缩包、Draw.io 图库文件 (.xml) 或单个 SVG 矢量图标，上传后自动完成安全校验并加入当前空间图元库。"
      footer={
        <>
          <Button variant="secondary" size="sm" onClick={() => setActiveModal('none')}>
            取消
          </Button>
          <Button
            variant="primary"
            size="sm"
            loading={busy}
            disabled={!selectedFile || !licenseAck}
            onClick={() => void handleUpload()}
          >
            校验并导入
          </Button>
        </>
      }
    >
      <div className="space-y-4">
        <Input
          label="图包名称"
          size="sm"
          value={packName}
          onChange={(e) => setPackName(e.target.value)}
        />

        <label className="flex flex-col items-center justify-center gap-2 rounded-xl border-2 border-dashed border-line-strong bg-subtle/70 p-6 text-center transition-colors hover:border-brand cursor-pointer">
          <UploadCloud className="h-7 w-7 text-brand" />
          <div className="text-xs font-semibold text-fg">
            {selectedFile ? selectedFile.name : '点击选择 .zip、.svg 或 Draw.io .xml 图库文件'}
          </div>
          <div className="text-[11px] text-fg-muted">
            支持 .zip / .svg / .xml 格式 · 单个文件最大 20 MB
          </div>
          <input
            type="file"
            accept=".zip,.svg,.xml"
            className="hidden"
            onChange={(e) => {
              setSelectedFile(e.target.files?.[0] ?? null);
              setErrorMsg(null);
              e.currentTarget.value = '';
            }}
          />
        </label>

        <div className="rounded-lg border border-line bg-subtle/60 p-2.5">
          <Checkbox
            size="sm"
            checked={licenseAck}
            onChange={(checked) => setLicenseAck(checked)}
            label="我确认对上传的自定义图标/品牌素材拥有合法使用授权（仅存于本租户隔离资产库）。"
          />
        </div>

        {errorMsg && <Alert tone="danger" title={errorMsg} />}
      </div>
    </Dialog>
  );
};
