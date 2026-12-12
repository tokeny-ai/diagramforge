import { engineRegistry } from '@/engine/engineRegistry.ts';
import { relayoutMindMap } from '@/engine/mindmapEngine.ts';
import {
  createFrameElement,
  fitCameraToBounds,
  flattenElementFields,
  rerouteAllEdges,
} from '@/engine/sceneBridge.ts';
import { api } from '@/lib/api.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

export function executeRenderStyleSwitch(next: 'formal' | 'sketch'): void {
  const engine = engineRegistry.engine;
  if (!engine) return;
  const docState = useDocumentStore.getState();
  const pushToast = useWorkbenchStore.getState().pushToast;
  if (docState.user?.role === 'viewer' || engine.readOnly) {
    pushToast({ kind: 'warning', title: '当前为只读模式', description: '不可切换渲染风格' });
    return;
  }
  engine.setRenderStyle(next);
  docState.setRenderStyle(next);
  if (docState.activeDoc) {
    void api.updateDocument(docState.activeDoc.id, { renderStyle: next }).catch(() => {});
  }
}

export function executeSmartAutoLayout(dir: 'TB' | 'LR'): void {
  const engine = engineRegistry.engine;
  if (!engine) return;
  const docState = useDocumentStore.getState();
  const pushToast = useWorkbenchStore.getState().pushToast;

  if (docState.user?.role === 'viewer' || engine.readOnly) {
    pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法执行自动排版' });
    return;
  }

  const liveElements = Array.from(engine.elements.values()).filter((e) => !e.isDeleted);
  const nonEdges = liveElements.filter((e) => e.type !== 'edge');
  const allEdges = liveElements.filter((e) => e.type === 'edge');

  // 1. Native MindMap detection (>50% non-edge nodes carry props.mindmap)
  const mindMapNodes = nonEdges.filter((e) => Boolean(e.props?.['mindmap']));
  if (nonEdges.length > 0 && mindMapNodes.length / nonEdges.length > 0.5) {
    const rootIds = new Set<string>();
    for (const n of mindMapNodes) {
      const mm = n.props?.['mindmap'] as { rootId?: string } | undefined;
      rootIds.add(mm?.rootId || n.id);
    }
    for (const rid of rootIds) {
      relayoutMindMap(engine, rid, '思维导图一键美化排版');
    }
    fitCameraToBounds(engine);
    docState.setViewportHud(Math.round(engine.camera.zoom * 100));
    docState.bumpSceneVersion();
    return;
  }

  // 2. Swimlane guard -> warn instead of scrambling lane-positioned nodes
  if (nonEdges.some((e) => e.type === 'swimlane')) {
    pushToast({
      kind: 'warning',
      title: '泳道图暂不建议使用一键美化排版',
      description: '泳道内节点依赖泳道坐标定位，建议使用「重路由全部正交连线」整理连线。',
    });
    return;
  }

  // 3. Manual Sequence Diagram guard -> detect >=2 vertical dashed lifelines
  const verticalDashedLifelines = allEdges.filter((e) => {
    const sp = e.props?.['sourcePoint'] as { x?: number; y?: number } | undefined;
    const tp = e.props?.['targetPoint'] as { x?: number; y?: number } | undefined;
    const rm = String(e.props?.['routeMode'] ?? '');
    const endMk = String(e.props?.['endMarker'] ?? e.props?.['arrowEnd'] ?? '');
    return (
      e.style?.strokeStyle === 'dashed' &&
      (rm === 'manual' || rm === 'manual-free') &&
      (endMk === 'none' || endMk === '') &&
      sp &&
      tp &&
      typeof sp.x === 'number' &&
      typeof tp.x === 'number' &&
      typeof sp.y === 'number' &&
      typeof tp.y === 'number' &&
      Math.abs(sp.x - tp.x) <= 3 &&
      Math.abs(tp.y - sp.y) >= 120
    );
  });
  if (verticalDashedLifelines.length >= 2) {
    pushToast({
      kind: 'warning',
      title: '时序图暂不建议使用一键美化排版',
      description: '时序图依赖生命线与消息时序坐标定位，自动重排会打乱时间顺序。',
    });
    return;
  }

  engine.runAutoLayout(dir);
  rerouteAllEdges(engine, { forceAuto: true });
  fitCameraToBounds(engine);
  docState.setViewportHud(Math.round(engine.camera.zoom * 100));
  docState.bumpSceneVersion();
}

export function executeEnterPresentation(): void {
  const engine = engineRegistry.engine;
  if (!engine) return;
  const docState = useDocumentStore.getState();
  const pushToast = useWorkbenchStore.getState().pushToast;
  const isReadOnly = docState.user?.role === 'viewer' || engine.readOnly;

  try {
    engine.enterPresentation();
    if (document.documentElement.requestFullscreen) {
      void document.documentElement.requestFullscreen().catch(() => {});
    }
  } catch {
    if (isReadOnly) {
      pushToast({
        kind: 'warning',
        title: '暂无 16:9 演播帧',
        description: '当前为只读模式，无法自动创建演播帧。',
      });
      return;
    }
    pushToast({
      kind: 'warning',
      title: '暂无 16:9 演播帧',
      description: '可一键按当前画布创建首帧并立刻演播。',
      actionLabel: '一键创建首帧',
      onAction: () => {
        if (engine.readOnly) {
          pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法创建演播帧' });
          return;
        }
        const frame = createFrameElement(engine, 40, 40);
        engine.applyLocalMutations(
          [{ kind: 'upsert_element', elementId: frame.id, elementType: 'frame', fields: flattenElementFields(frame) }],
          '创建首帧',
        );
        docState.bumpSceneVersion();
        engine.enterPresentation(frame.id);
      },
    });
  }
}
