import React from 'react';
import { ToastViewport, type ToastItem, type Tone } from '@tokeny/ui';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

const KIND_TO_TONE: Record<string, Tone> = {
  success: 'success',
  error: 'danger',
  warning: 'warning',
  info: 'info',
};

export const ToastContainer: React.FC = () => {
  const toasts = useWorkbenchStore((s) => s.toasts);
  const dismissToast = useWorkbenchStore((s) => s.dismissToast);

  const items: ToastItem[] = toasts.map((t) => ({
    id: t.id,
    title: t.title,
    description: t.description,
    tone: KIND_TO_TONE[t.kind] ?? 'brand',
    action:
      t.actionLabel && t.onAction
        ? { label: t.actionLabel, onClick: t.onAction }
        : undefined,
  }));

  return <ToastViewport items={items} onDismiss={dismissToast} />;
};
