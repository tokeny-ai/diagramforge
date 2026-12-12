import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { FindBar } from '@tokeny/ui';
import { compareFractionalZIndex, type SceneElement } from '@canvas-engine/index.ts';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { fitCameraToBounds } from '@/engine/sceneBridge.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';

interface CanvasFindBarProps {
  open: boolean;
  onClose: () => void;
}

function elementMatchesQuery(el: SceneElement, qLower: string): boolean {
  if (el.isDeleted) return false;
  if (el.label?.text && el.label.text.toLowerCase().includes(qLower)) return true;

  const props = el.props;
  if (!props) return false;

  const title = props['title'];
  if (typeof title === 'string' && title.toLowerCase().includes(qLower)) return true;

  const tableName = props['tableName'];
  if (typeof tableName === 'string' && tableName.toLowerCase().includes(qLower)) return true;

  const columns = props['columns'];
  if (Array.isArray(columns)) {
    for (const col of columns) {
      if (col && typeof col === 'object' && 'name' in col && typeof col.name === 'string') {
        if (col.name.toLowerCase().includes(qLower)) return true;
      }
    }
  }

  const edgeLabel = props['edgeLabel'] as { text?: unknown } | undefined;
  if (edgeLabel && typeof edgeLabel.text === 'string' && edgeLabel.text.toLowerCase().includes(qLower)) {
    return true;
  }

  return false;
}

export const CanvasFindBar: React.FC<CanvasFindBarProps> = ({ open, onClose }) => {
  const [query, setQuery] = useState('');
  const [activeIndex, setActiveIndex] = useState(0);

  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const docLoadNonce = useDocumentStore((s) => s.docLoadNonce);
  const presenterActive = useDocumentStore((s) => s.presenter.active);
  const setViewportHud = useDocumentStore((s) => s.setViewportHud);

  const matchIds = useMemo<string[]>(() => {
    void sceneVersion;
    void docLoadNonce;
    if (!open) return [];
    const q = query.trim().toLowerCase();
    if (!q) return [];
    const engine = engineRegistry.engine;
    if (!engine) return [];
    const matched: SceneElement[] = [];
    for (const el of engine.elements.values()) {
      if (elementMatchesQuery(el, q)) matched.push(el);
    }
    matched.sort((a, b) => compareFractionalZIndex(a, b));
    return matched.map((el) => el.id);
  }, [open, query, sceneVersion, docLoadNonce]);

  const safeIndex = matchIds.length > 0 ? Math.min(activeIndex, matchIds.length - 1) : 0;

  const focusMatch = useCallback(
    (id: string) => {
      const engine = engineRegistry.engine;
      if (!engine) return;
      engine.selectElements([id]);
      fitCameraToBounds(engine, [id], 120);
      setViewportHud(Math.round(engine.camera.zoom * 100));
    },
    [setViewportHud],
  );

  useEffect(() => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    if (!open || presenterActive || matchIds.length === 0) {
      engineRegistry.setHighlightedIds(null);
      return;
    }
    engineRegistry.setHighlightedIds(matchIds);
  }, [open, presenterActive, matchIds]);

  useEffect(() => {
    return () => {
      engineRegistry.setHighlightedIds(null);
    };
  }, []);

  useEffect(() => {
    setActiveIndex(0);
  }, [query, docLoadNonce]);

  const handleClose = useCallback(() => {
    engineRegistry.setHighlightedIds(null);
    onClose();
  }, [onClose]);

  const stepMatch = useCallback(
    (delta: 1 | -1) => {
      if (matchIds.length === 0) return;
      const next = (safeIndex + delta + matchIds.length) % matchIds.length;
      setActiveIndex(next);
      focusMatch(matchIds[next]);
    },
    [matchIds, safeIndex, focusMatch],
  );

  return (
    <FindBar
      open={open && !presenterActive}
      query={query}
      onQueryChange={setQuery}
      totalMatches={matchIds.length}
      activeIndex={safeIndex}
      onPrev={() => stepMatch(-1)}
      onNext={() => stepMatch(1)}
      onClose={handleClose}
      placeholder="在画布中查找节点 / 字段 / 连线..."
      testId="canvas-find-bar"
      inputTestId="canvas-find-input"
      counterTestId="canvas-find-counter"
      className="absolute top-3 right-3 z-30"
    />
  );
};
