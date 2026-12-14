import { describe, expect, it, vi } from 'vitest';
import {
  CanvasEngine,
  countPolylinePenetrations,
  crc32,
  encodeSnapshotFrame,
  rectToObstacleBox,
  resolveLabelPadding,
  SNAPSHOT_FLAG_ROLLBACK_RESET,
  type PortAnchor,
} from '@canvas-engine/index.ts';
import {
  TOKENY_ECOSYSTEM_APPS,
  formatDisplayEmail,
} from './components/TokenyEcosystem.tsx';
import { computeFloatingBarPosition } from './components/FloatingSelectionBar.tsx';
import {
  createSSEDecoder,
  inferPromptDefaultScope,
  rewindTurnText,
} from './components/right/AICopilotPanel.tsx';
import {
  deriveSessionTitle,
  useAgentSessionStore,
} from './components/right/agentSessionStore.ts';
import { ProgressiveCanvasPlayer } from './engine/progressiveCanvasPlayer.ts';
import {
  buildConnectedEdgeRerouteMutations,
  buildElementWithLayout,
  createEdgeBetweenNodes,
  createShapeElement,
  flattenElementFields,
  hydrateSceneDocumentIntoEngine,
  moveElementsIntoGroup,
  moveElementsOutOfGroup,
  quickSpawnConnectedNode,
  ungroupSelectedElement,
  updateConnectedEdgesLivePreview,
} from './engine/sceneBridge.ts';
import { normalizeSceneForGo, notifyQuotaExceeded, registerQuotaHandler } from './lib/api.ts';
import { fitImageSize, imagesForRetry } from './lib/imageAttachments.ts';
import { buildFlagshipFallbackScene, runLocalFallbackAudit } from './lib/defaultScenes.ts';
import {
  exportSceneToSVG,
  extractDfgSceneFromPng,
  generateClientReadOnlyCode,
  injectDfg2SceneIntoPng,
} from './lib/exportEngine.ts';
import { sanitizeSvgForBitmap } from './lib/iconPool.ts';
import { FILL_SWATCHES, FREEHAND_INK_SWATCHES, STROKE_SWATCHES } from './lib/swatches.ts';
import { isTeamTemplate, toSafeThumbDataUrl } from './lib/templateUtils.ts';
import { parseAppRoute } from './lib/router.ts';
import { useRuntimePolicyStore } from './store/useRuntimePolicyStore.ts';
import {
  DEFAULT_AI_DOCK_WIDTH,
  LEFT_PANEL_WIDTH,
  MAX_AI_DOCK_WIDTH,
  MIN_AI_DOCK_WIDTH,
  MIN_CANVAS_WIDTH,
  RIGHT_INSPECTOR_WIDTH,
  isPerfDebugEnabled,
  resolveWorkbenchLayout,
  useWorkbenchStore,
} from './store/useWorkbenchStore.ts';

function makeMinimalValidPng(): Uint8Array {
  // 8-byte signature + minimal IHDR + IEND with valid CRC32
  const sig = new Uint8Array([137, 80, 78, 71, 13, 10, 26, 10]);
  const ihdrData = new Uint8Array(13);
  const ihdrDv = new DataView(ihdrData.buffer);
  ihdrDv.setUint32(0, 1, false);
  ihdrDv.setUint32(4, 1, false);
  ihdrData[8] = 8; // bit depth
  ihdrData[9] = 6; // RGBA

  const buildChunk = (typeStr: string, data: Uint8Array): Uint8Array => {
    const out = new Uint8Array(12 + data.length);
    const dv = new DataView(out.buffer);
    dv.setUint32(0, data.length, false);
    for (let i = 0; i < 4; i++) out[4 + i] = typeStr.charCodeAt(i);
    out.set(data, 8);
    dv.setUint32(8 + data.length, crc32(out.subarray(4, 8 + data.length)), false);
    return out;
  };

  const ihdr = buildChunk('IHDR', ihdrData);
  const iend = buildChunk('IEND', new Uint8Array(0));
  const full = new Uint8Array(sig.length + ihdr.length + iend.length);
  full.set(sig, 0);
  full.set(ihdr, sig.length);
  full.set(iend, sig.length + ihdr.length);
  return full;
}

describe('DiagramForge M3 Workbench Shell & Integration', () => {
  it('enforces canvasWidth >= 680px at both 1440x900 and 1280x720 with mutual exclusion', () => {
    // 1440px: Left(248) + AI(380) => 812 >= 680 (both stay open)
    const wide = resolveWorkbenchLayout(1440, {
      toggle: 'right',
      currentLeft: true,
      targetRightDrawer: 'ai',
    });
    expect(wide.leftOpen).toBe(true);
    expect(wide.rightDrawer).toBe('ai');
    expect(wide.canvasWidth).toBe(1440 - LEFT_PANEL_WIDTH - DEFAULT_AI_DOCK_WIDTH);
    expect(wide.canvasWidth).toBeGreaterThanOrEqual(MIN_CANVAS_WIDTH);

    // 1280px: Left(248) + Inspector(300) => 732 >= 680 (both fit!)
    const narrowInsp = resolveWorkbenchLayout(1280, {
      toggle: 'right',
      currentLeft: true,
      targetRightDrawer: 'inspector',
    });
    expect(narrowInsp.leftOpen).toBe(true);
    expect(narrowInsp.rightDrawer).toBe('inspector');
    expect(narrowInsp.canvasWidth).toBe(1280 - LEFT_PANEL_WIDTH - RIGHT_INSPECTOR_WIDTH);
    expect(narrowInsp.canvasWidth).toBeGreaterThanOrEqual(MIN_CANVAS_WIDTH);

    // 1280px: opening AI(380) auto-collapses Left(248) so canvas stays 900 >= 680
    const narrowAi = resolveWorkbenchLayout(1280, {
      toggle: 'right',
      currentLeft: true,
      targetRightDrawer: 'ai',
    });
    expect(narrowAi.leftOpen).toBe(false);
    expect(narrowAi.rightDrawer).toBe('ai');
    expect(narrowAi.canvasWidth).toBe(1280 - DEFAULT_AI_DOCK_WIDTH);
    expect(narrowAi.canvasWidth).toBeGreaterThanOrEqual(MIN_CANVAS_WIDTH);
  });

  it('clamps the docked AI panel width to the viewport and restores the persisted width', async () => {
    const storage = new Map<string, string>();
    vi.stubGlobal('window', {
      innerWidth: 1440,
      location: { search: '' },
      localStorage: {
        getItem: (k: string) => storage.get(k) ?? null,
        setItem: (k: string, v: string) => void storage.set(k, v),
        removeItem: (k: string) => void storage.delete(k),
      },
    });
    const prev = useWorkbenchStore.getState();
    try {
      useWorkbenchStore.setState({
        viewportWidth: 1440,
        leftOpen: true,
        rightDrawer: 'none',
        aiDockWidth: DEFAULT_AI_DOCK_WIDTH,
      });
      const wb = useWorkbenchStore.getState();

      wb.setAiDockWidth(100);
      expect(useWorkbenchStore.getState().aiDockWidth).toBe(MIN_AI_DOCK_WIDTH);

      // 1440 - 680 canvas - 248 left panel leaves 512px for the dock.
      wb.setAiDockWidth(2000);
      expect(useWorkbenchStore.getState().aiDockWidth).toBe(1440 - MIN_CANVAS_WIDTH - LEFT_PANEL_WIDTH);

      useWorkbenchStore.setState({ viewportWidth: 2560, leftOpen: false });
      wb.setAiDockWidth(2000);
      expect(useWorkbenchStore.getState().aiDockWidth).toBe(MAX_AI_DOCK_WIDTH);

      // Shrinking the viewport while docked re-clamps the dock against the open side panels.
      useWorkbenchStore.setState({ aiPanelMode: 'docked', leftOpen: true });
      wb.setViewportWidth(1600);
      expect(useWorkbenchStore.getState().aiDockWidth).toBe(1600 - MIN_CANVAS_WIDTH - LEFT_PANEL_WIDTH);

      wb.setAiDockWidth(456);
      expect(storage.get('dfg.aiDockWidth')).toBe('456');

      // Fresh module evaluation is the point: the store reads the persisted width only at init.
      vi.resetModules();
      const fresh = await import('./store/useWorkbenchStore.ts');
      expect(fresh.useWorkbenchStore.getState().aiDockWidth).toBe(456);
    } finally {
      vi.unstubAllGlobals();
      useWorkbenchStore.setState({
        viewportWidth: prev.viewportWidth,
        leftOpen: prev.leftOpen,
        rightDrawer: prev.rightDrawer,
        aiPanelMode: prev.aiPanelMode,
        aiDockWidth: prev.aiDockWidth,
      });
    }
  });

  it('enforces CE zero-commercial-noise guard and SaaS 402 quota prompt isolation', () => {
    const store = useRuntimePolicyStore.getState();
    store.applyPolicy({
      saasMode: false,
      plan: 'ce',
      maxElementsPerDoc: 20000,
      maxExportScale: 4,
    });
    expect(useRuntimePolicyStore.getState().isCommercialUiEnabled()).toBe(false);
    store.setQuotaPrompt({
      code: 'DFG_QUOTA_EXCEEDED',
      reason: 'ai_credits_exceeded',
      message: 'Should be blocked in CE',
    });
    expect(useRuntimePolicyStore.getState().quotaPrompt).toBeNull();

    // SaaS mode allows non-blocking 402 prompt
    store.applyPolicy({
      saasMode: true,
      plan: 'free',
      maxElementsPerDoc: 5000,
      maxExportScale: 2,
    });
    expect(useRuntimePolicyStore.getState().isCommercialUiEnabled()).toBe(true);
    store.setQuotaPrompt({
      code: 'DFG_QUOTA_EXCEEDED',
      reason: 'ai_credits_exceeded',
      message: 'Monthly AI credits reached',
      supportsByokEscape: true,
      supportsOfflineEscape: true,
    });
    expect(useRuntimePolicyStore.getState().quotaPrompt?.reason).toBe('ai_credits_exceeded');
    store.setQuotaPrompt(null);
  });

  it('blocks XSS SVG payloads via sanitizeSvgForBitmap (X-01)', () => {
    const evil1 = '<svg xmlns="http://www.w3.org/2000/svg"><script>window.__xss=1</script><rect width="10" height="10"/></svg>';
    const evil2 = '<svg xmlns="http://www.w3.org/2000/svg"><foreignObject><body>hi</body></foreignObject></svg>';
    const evil3 = '<svg xmlns="http://www.w3.org/2000/svg"><rect onload="alert(1)" width="10" height="10"/></svg>';
    const good = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M2 2h20v20H2z" stroke="currentColor"/></svg>';

    expect(sanitizeSvgForBitmap(evil1).safe).toBe(false);
    expect(sanitizeSvgForBitmap(evil2).safe).toBe(false);
    expect(sanitizeSvgForBitmap(evil3).safe).toBe(false);
    const res = sanitizeSvgForBitmap(good, '#4F46E5');
    expect(res.safe).toBe(true);
    expect(res.svg).toContain('#4F46E5');
  });

  it('round-trips SceneDocument through DFG2 .dfg.png (deflate-raw iTXt + CRC32)', async () => {
    const scene = buildFlagshipFallbackScene('doc_roundtrip_test');
    const basePng = makeMinimalValidPng();
    const embedded = await injectDfg2SceneIntoPng(basePng, scene);
    const restored = await extractDfgSceneFromPng(embedded);

    expect(restored.docId).toBe(scene.docId);
    expect(restored.title).toBe(scene.title);
    expect(Object.keys(restored.elements).length).toBe(Object.keys(scene.elements).length);

    const svg = await exportSceneToSVG(scene, { textMode: 'editable' });
    expect(svg).toContain('<svg ');
    expect(svg).toContain('API 网关');

    const mermaid = generateClientReadOnlyCode(scene, 'mermaid');
    expect(mermaid).toContain('flowchart LR');
  });

  it('hydrates flagship 3-frame scene into CanvasEngine preserving styles, props, undo, and F5 presenter', () => {
    const scene = buildFlagshipFallbackScene('doc_flagship_test');
    const engine = new CanvasEngine({
      docId: scene.docId,
      tenantId: 'tnt_default',
      actorId: 'usr_local',
      clientId: 'clt_test',
    });
    hydrateSceneDocumentIntoEngine(engine, scene);

    // Mutate one node and verify unrelated nodes retain full style & props after CRDT projection
    engine.applyLocalMutations(
      [{ kind: 'set_fields', elementId: 'elm_n_gw', fields: { 'style.fill': '#DBEAFE' } }],
      '改网关背景色',
    );
    expect(engine.elements.get('elm_n_gw')?.style.fill).toBe('#DBEAFE');
    expect(engine.elements.get('elm_n_order')?.style.stroke).toBe('#059669');
    expect(engine.elements.get('elm_frame_01')?.props?.['frameOrder']).toBe(1);

    // F5 Presentation enters cleanly with 3 frames sorted deterministically
    const st = engine.enterPresentation();
    expect(st.active).toBe(true);
    expect(st.totalFrames).toBe(3);
    expect(st.activeFrameIndex).toBe(0);
    engine.exitPresentation();

    // Undo restores previous fill
    const undoRes = engine.undo();
    expect(undoRes.status).toBe('applied');
    expect(engine.elements.get('elm_n_gw')?.style.fill).toBe('#EEF2FF');

    // Offline audit returns structured score & findings
    const audit = runLocalFallbackAudit(scene);
    expect(audit.score).toBeGreaterThanOrEqual(40);
    expect(audit.engine).toBe('offline_rules');
    engine.destroy();
  });

  it('R-P3 Gate B: adopts server clientId, aligns localOpId, emits undo/redo op.batch, drops pendingOps on rollback', () => {
    const engine = new CanvasEngine({
      docId: 'doc_gate_b_sync',
      tenantId: 'tnt_default',
      actorId: 'usr_alice',
      clientId: 'clt_local_tmp',
    });

    // 1. Adopt server-assigned clientId updates engine, HLC clock nodeId, and undoManager
    engine.adoptClientId('clt_srv_9988');
    expect(engine.clientId).toBe('clt_srv_9988');
    expect(engine.hlcClock.nodeId).toBe('clt_srv_9988');
    expect(engine.hlcClock.tick()).toContain(':clt_srv_9988');

    // 2. Track web.op.committed for local mutation + undo + redo
    const committed: Array<{ opKind: string; clientOpId: string; localOpId: string; hlc: string }> = [];
    engine.on('web.op.committed', ({ opKind, chunks }) => {
      for (const ch of chunks) {
        committed.push({
          opKind,
          clientOpId: ch.record.clientOpId,
          localOpId: ch.record.localOpId,
          hlc: ch.frame.payload.hlc,
        });
      }
    });

    const { chunks } = engine.applyLocalMutations(
      [{ kind: 'upsert_element', elementId: 'elm_u1', elementType: 'shape', fields: { x: 10, y: 20, 'style.fill': '#FFFFFF' } }],
      'create',
    );
    expect(chunks[0].record.localOpId).toBe(`lop_${chunks[0].record.clientOpId}`);

    engine.applyLocalMutations(
      [{ kind: 'set_fields', elementId: 'elm_u1', fields: { 'style.fill': '#EEF2FF' } }],
      'recolor',
    );

    const undoRes = engine.undo();
    expect(undoRes.status).toBe('applied');
    expect(committed[committed.length - 1].opKind).toBe('undo');
    expect(committed[committed.length - 1].localOpId).toBe(`lop_${committed[committed.length - 1].clientOpId}`);
    expect(engine.elements.get('elm_u1')?.style.fill).toBe('#FFFFFF');

    const redoRes = engine.redo();
    expect(redoRes.status).toBe('applied');
    expect(committed[committed.length - 1].opKind).toBe('redo');
    expect(engine.elements.get('elm_u1')?.style.fill).toBe('#EEF2FF');

    // 3. Rollback snapshot drops pending ops instead of replaying them
    const rawJson = new TextEncoder().encode(JSON.stringify(engine.crdtState.toSerialized()));
    const rbFrame = encodeSnapshotFrame(50, SNAPSHOT_FLAG_ROLLBACK_RESET, rawJson.byteLength, rawJson);
    const pendingStub = chunks[0].record;
    const rbRes = engine.loadSnapshotBytes(rbFrame, [pendingStub], 'resync');
    expect(rbRes.sanitizedPending).toHaveLength(0);
    expect(rbRes.droppedOpIds).toContain(pendingStub.localOpId);
    expect(engine.undoManager.canUndo).toBe(false);
    engine.destroy();
  });

  it('R-P3 Gate B: normalizes Go style/label keys, hardens SVG/tintColor XSS, and deduplicates toasts', async () => {
    const scene = buildFlagshipFallbackScene('doc_norm_test');
    const normalized = normalizeSceneForGo(scene);
    const gw = normalized.elements['elm_n_gw'];
    expect(typeof gw.style.shadow).toBe('boolean');
    expect(gw.style.shadow).toBe(true);
    expect(gw.style.radius).toBe(10);
    expect(gw.style.cornerRadius).toBeUndefined();
    expect(gw.label?.color).toBe('#0F172A');
    expect(gw.label?.textColor).toBeUndefined();

    // SVG sanitizer strips root style/href/xlink:href and validates tintColor hex
    const trickySvg =
      '<svg xmlns="http://www.w3.org/2000/svg" style="background:url(x)" href="https://evil.example/x"><path d="M0 0" stroke="currentColor" style="fill:red" xlink:href="#bad"/></svg>';
    const sanitized = sanitizeSvgForBitmap(trickySvg, '" onclick="alert(1)');
    expect(sanitized.safe).toBe(true);
    expect(sanitized.svg).not.toContain('onclick');
    expect(sanitized.svg).not.toContain('style=');
    expect(sanitized.svg).not.toContain('href=');
    expect(sanitized.svg).toContain('#4F46E5');

    // SVG exporter coerces non-finite numbers and escapes attributes
    const badScene = buildFlagshipFallbackScene('doc_svg_sec');
    (badScene.elements['elm_n_gw'] as unknown as { opacity: unknown }).opacity = '1" onload="alert(1)';
    const svgOut = await exportSceneToSVG(badScene, { textMode: 'editable' });
    expect(svgOut).not.toContain('onload=');

    // Toast deduplication
    const wb = useWorkbenchStore.getState();
    wb.pushToast({ kind: 'success', title: 'SQL DDL → ER 图导入成功', description: '画布已更新' });
    wb.pushToast({ kind: 'success', title: 'SQL DDL → ER 图导入成功', description: '画布已更新' });
    const matches = useWorkbenchStore.getState().toasts.filter((t) => t.title === 'SQL DDL → ER 图导入成功');
    expect(matches).toHaveLength(1);
  });

  it('Tokeny SSO & Managed AI: enforces rechargeUrl CTA and disables BYOK escape when managedAiOnly=true', () => {
    const store = useRuntimePolicyStore.getState();
    store.applySsoConfig({
      ssoEnabled: true,
      providerName: 'Tokeny',
      managedAiOnly: true,
      defaultAiModel: 'deepseek-chat',
      rechargeUrl: 'https://tokeny-ai.com/membership',
    });
    expect(useRuntimePolicyStore.getState().ssoEnabled).toBe(true);
    expect(useRuntimePolicyStore.getState().managedAiOnly).toBe(true);
    expect(useRuntimePolicyStore.getState().isCommercialUiEnabled()).toBe(true);

    registerQuotaHandler((card) => useRuntimePolicyStore.getState().setQuotaPrompt(card));
    notifyQuotaExceeded(402, 'DFG_QUOTA_EXCEEDED', 'Tokeny 积分余额不足', {
      reason: 'ai_credits_exceeded',
      rechargeUrl: 'https://tokeny-ai.com/membership?from=diagramforge',
    });

    const prompt = useRuntimePolicyStore.getState().quotaPrompt;
    expect(prompt).not.toBeNull();
    expect(prompt?.rechargeUrl).toBe('https://tokeny-ai.com/membership?from=diagramforge');
    expect(prompt?.supportsByokEscape).toBe(false);
    expect(prompt?.supportsOfflineEscape).toBe(true);

    // Reset back to CE defaults for clean state
    store.setQuotaPrompt(null);
    store.applySsoConfig({
      ssoEnabled: false,
      providerName: 'Tokeny',
      managedAiOnly: false,
      defaultAiModel: 'deepseek-chat',
      rechargeUrl: '',
    });
  });

  it('Tokeny SaaS Ecosystem: masks synthetic @sso.tokeny.local emails, registers 4 apps, and hides PerfHud by default', () => {
    expect(formatDisplayEmail('tokeny-10086@sso.tokeny.local')).toBe('Tokeny 统一账号');
    expect(formatDisplayEmail('TOKENY-42@SSO.TOKENY.LOCAL')).toBe('Tokeny 统一账号');
    expect(formatDisplayEmail('')).toBe('Tokeny 统一账号');
    expect(formatDisplayEmail(null, '本地会话')).toBe('本地会话');
    expect(formatDisplayEmail('alice@company.com')).toBe('alice@company.com');

    expect(TOKENY_ECOSYSTEM_APPS.map((a) => a.id)).toEqual(
      expect.arrayContaining(['lumagrid', 'inkgrid', 'phasegrid', 'diagramforge', 'taskgrid']),
    );
    expect(TOKENY_ECOSYSTEM_APPS.find((a) => a.id === 'diagramforge')?.current).toBe(true);

    expect(parseAppRoute('/workspace')).toEqual({ page: 'projects', section: undefined });
    expect(parseAppRoute('/workspace/templates')).toEqual({ page: 'projects', section: 'templates' });
    expect(parseAppRoute('/projects')).toEqual({ page: 'projects', section: undefined });
    expect(parseAppRoute('/editor')).toEqual({ page: 'editor', docId: undefined, approvalId: undefined });
    // Malformed percent-encoding in a pasted/bookmarked URL must not crash route parsing
    expect(parseAppRoute('/editor/doc_%E0%A4%A', '', '')).toEqual({
      page: 'editor',
      docId: 'doc_%E0%A4%A',
      approvalId: undefined,
    });

    expect(isPerfDebugEnabled()).toBe(false);
    useWorkbenchStore.getState().togglePerfHud();
    expect(useWorkbenchStore.getState().perfHudOpen).toBe(false);

    expect(FILL_SWATCHES.length).toBeGreaterThanOrEqual(8);
    expect(STROKE_SWATCHES.length).toBeGreaterThanOrEqual(6);
    expect(FREEHAND_INK_SWATCHES.length).toBeGreaterThanOrEqual(6);
    expect(
      isTeamTemplate({
        slug: 'tpl_team_arch',
        name: 'T',
        nameZh: '团队架构',
        description: '测试模板',
        renderStyle: 'formal',
        category: 'team',
        elementCount: 2,
        frameCount: 0,
      }),
    ).toBe(true);
    expect(toSafeThumbDataUrl('<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>')).toBeNull();
  });

  it('ReAct Copilot Intent Routing: routes full flowchart/diagram requests to generate even on non-empty canvas while preserving patch for incremental/selected edits', () => {
    // Non-empty canvas (e.g. demo doc with 12 elements, 0 selected):
    // Full flowchart / swimlane / redesign requests MUST route to 'generate', never hijacked into 'patch'
    expect(inferPromptDefaultScope('帮我画一个电商订单支付与退款审批流程图', 12, 0)).toBe('generate');
    expect(inferPromptDefaultScope('生成跨部门采购报销泳道图', 12, 0)).toBe('generate');
    expect(inferPromptDefaultScope('重新设计完整的微服务架构图', 12, 0)).toBe('generate');
    expect(inferPromptDefaultScope('flowchart TB; A-->B', 12, 0)).toBe('generate');

    // Incremental edits on non-empty canvas stay 'patch'
    expect(inferPromptDefaultScope('在订单服务旁增加一层 Redis 缓存', 12, 0)).toBe('patch');
    expect(inferPromptDefaultScope('补充 Prometheus 监控与飞书告警节点', 12, 0)).toBe('patch');
    expect(inferPromptDefaultScope('', 12, 0)).toBe('patch');

    // Explicit selection ALWAYS routes to 'patch'
    expect(inferPromptDefaultScope('画一个审批分支流程图', 12, 2)).toBe('patch');

    // Empty canvas (< 2 elements, 0 selected) ALWAYS routes to 'generate'
    expect(inferPromptDefaultScope('加一个网关', 0, 0)).toBe('generate');
  });

  it('Tokeny Multi-Session Agent Store: creates tabs, auto-titles first prompt, branches sessions, and closes/deletes cleanly', () => {
    const store = useAgentSessionStore.getState();
    store.bindScope('wks_test_multi_session');

    const s1 = useAgentSessionStore.getState().activeSessionId;
    expect(deriveSessionTitle('画一个完整的企业费用报销与多级审批闭环流程图')).toBe('画一个完整的企业费用报销与多级审批闭…');

    const u1 = useAgentSessionStore.getState().appendTurn(s1, {
      role: 'user',
      text: '画一个采购审批流程图',
      status: 'done',
    });
    useAgentSessionStore.getState().appendTurn(s1, {
      role: 'assistant',
      text: '已完成采购审批流程图构建。',
      status: 'done',
    });

    const s1Record = useAgentSessionStore.getState().sessions.find((s) => s.id === s1);
    expect(s1Record?.title).toBe('画一个采购审批流程图');
    expect(s1Record?.turns).toHaveLength(2);

    // Create 2nd session tab
    const s2 = useAgentSessionStore.getState().createSession('doc_1');
    expect(s2).not.toBe(s1);
    expect(useAgentSessionStore.getState().openTabIds).toContain(s1);
    expect(useAgentSessionStore.getState().openTabIds).toContain(s2);
    expect(useAgentSessionStore.getState().activeSessionId).toBe(s2);

    // Branch from s1's first user turn
    const branchedId = useAgentSessionStore.getState().branchSessionFromTurn(s1, u1);
    expect(branchedId).not.toBeNull();
    const branched = useAgentSessionStore.getState().sessions.find((s) => s.id === branchedId);
    expect(branched?.turns).toHaveLength(1);
    expect(branched?.title).toContain('分支');

    // Close empty s2 tab drops empty untitled session cleanly
    useAgentSessionStore.getState().closeTab(s2);
    expect(useAgentSessionStore.getState().openTabIds).not.toContain(s2);
  });

  it('ProgressiveCanvasPlayer: streams multi-stage canvas steps without polluting CRDT undo stack and commits as 1 atomic Ctrl+Z tx', () => {
    const engine = new CanvasEngine({
      docId: 'doc_prog_player',
      tenantId: 'tnt_default',
      actorId: 'usr_alice',
      clientId: 'clt_prog',
    });

    // Seed 1 initial box before Agent starts
    engine.applyLocalMutations(
      [
        {
          kind: 'upsert_element',
          elementId: 'elm_old',
          elementType: 'shape',
          fields: { x: 40, y: 40, width: 140, height: 60 },
        },
      ],
      '初始节点',
    );
    const baselineUndoDepth = engine.undoManager.undoStack.length;
    expect(baselineUndoDepth).toBe(1);

    const player = new ProgressiveCanvasPlayer();
    player.start(engine, { isFullGenerate: true });

    const stage1Scene = buildFlagshipFallbackScene('doc_prog_player');
    // Stage 1: subset of 2 elements
    const allEntries = Object.entries(stage1Scene.elements);
    const partialElements = Object.fromEntries(allEntries.slice(0, 2));
    player.enqueueCanvasStep(
      { ...stage1Scene, elements: partialElements },
      Object.keys(partialElements),
      [],
    );

    // Visual engine immediately removed elm_old and started revealing Stage 1, while CRDT undo stack is STILL untouched!
    expect(engine.elements.has('elm_old')).toBe(false);
    expect(engine.undoManager.undoStack.length).toBe(baselineUndoDepth);

    // Stage 2: full scene arrives
    player.enqueueCanvasStep(stage1Scene, Object.keys(stage1Scene.elements), []);
    expect(engine.undoManager.undoStack.length).toBe(baselineUndoDepth);

    // Final atomic commit records EXACTLY ONE UndoTransaction
    const commitRes = player.commitAtomic({
      finalScene: stage1Scene,
      summary: 'AI 渐进式绘制完成',
      isPatchMode: false,
      docId: 'doc_prog_player',
    });
    expect(commitRes.appliedCount).toBeGreaterThan(2);
    expect(commitRes.txId).toBeTruthy();
    expect(engine.undoManager.undoStack.length).toBe(baselineUndoDepth + 1);

    // Single Ctrl+Z reverts the entire multi-stage AI run back to elm_old!
    const undoRes = engine.undo();
    expect(undoRes.status).toBe('applied');
    expect(engine.elements.has('elm_old')).toBe(true);
    engine.destroy();
  });

  it('Chronological Agent Timeline & Floating/Docked AI Panel: interleaves text and tools, clears running spinners, and toggles floating <-> docked', () => {
    const store = useAgentSessionStore.getState();
    store.bindScope('wks_test_chronological_timeline');
    const sid = useAgentSessionStore.getState().activeSessionId;

    const tid = useAgentSessionStore.getState().appendTurn(sid, {
      role: 'assistant',
      text: '',
      processItems: [],
      blocks: [],
      status: 'streaming',
    });

    // Interleave: text -> tool_start (running) -> tool_end (done, subtitle cleared) -> text
    useAgentSessionStore.getState().appendTurnTextDelta(sid, tid, '先规划外网接入层。');
    useAgentSessionStore.getState().upsertProcessItem(sid, tid, {
      id: 'call_1',
      kind: 'tool',
      title: '读取画布',
      subtitle: '读取画布结构中...',
      status: 'running',
    });
    useAgentSessionStore.getState().upsertProcessItem(sid, tid, {
      id: 'call_1',
      kind: 'tool',
      title: '读取画布',
      subtitle: '',
      status: 'done',
      durationMs: 120,
    });
    useAgentSessionStore.getState().appendTurnTextDelta(sid, tid, '已完成机房拓扑图构建。');

    const turn = useAgentSessionStore
      .getState()
      .sessions.find((s) => s.id === sid)
      ?.turns.find((t) => t.id === tid);

    expect(turn?.blocks?.map((b) => b.kind)).toEqual(['text', 'process', 'text']);
    expect(turn?.blocks?.[0]).toMatchObject({ kind: 'text', text: '先规划外网接入层。' });
    expect(turn?.blocks?.[1]).toMatchObject({
      kind: 'process',
      item: { id: 'call_1', status: 'done', subtitle: undefined, durationMs: 120 },
    });
    expect(turn?.blocks?.[2]).toMatchObject({ kind: 'text', text: '已完成机房拓扑图构建。' });
    expect(turn?.text).toBe('先规划外网接入层。\n\n已完成机房拓扑图构建。');

    // Floating <-> Docked AI panel transitions
    const wb = useWorkbenchStore.getState();
    wb.setAiPanelMode('closed');
    expect(useWorkbenchStore.getState().aiPanelMode).toBe('closed');
    wb.openAiPanel();
    expect(useWorkbenchStore.getState().aiPanelMode).toBe('floating');
    wb.toggleAiDock();
    expect(useWorkbenchStore.getState().aiPanelMode).toBe('docked');
    wb.toggleAiDock();
    expect(useWorkbenchStore.getState().aiPanelMode).toBe('floating');
    wb.toggleAiPanel();
    expect(useWorkbenchStore.getState().aiPanelMode).toBe('closed');
  });
});

describe('AI copilot SSE decoder', () => {
  it('decodes identically regardless of where chunk boundaries fall', () => {
    const stream =
      ': keepalive\r\n' +
      'event: ai.delta\r\ndata: {"text":"绘制订单"}\r\n\r\n' +
      'event: ai.step\rdata: line1\rdata: line2\r\r' +
      'event: ai.done\ndata: {"ok":true}';
    const bytes = new TextEncoder().encode(stream);
    const expected = [
      { event: 'ai.delta', data: '{"text":"绘制订单"}' },
      { event: 'ai.step', data: 'line1\nline2' },
      { event: 'ai.done', data: '{"ok":true}' },
    ];
    for (let size = 1; size <= bytes.length; size++) {
      const got: Array<{ event: string; data: string }> = [];
      const decoder = createSSEDecoder((msg) => got.push({ event: msg.event, data: msg.data }));
      for (let i = 0; i < bytes.length; i += size) decoder.push(bytes.subarray(i, i + size));
      decoder.end();
      expect(got, `chunk size ${size}`).toEqual(expected);
    }
  });

  it('rewinds a retried turn across process rows and rebuilds the paragraph joins', () => {
    const proc = { id: 'call_1', kind: 'tool' as const, title: '读取画布', status: 'done' as const };
    const turn = {
      id: 't1',
      role: 'assistant' as const,
      text: '先读画布。\n\n开始绘制',
      blocks: [
        { id: 'b1', kind: 'text' as const, text: '先读画布。' },
        { id: 'b2', kind: 'process' as const, item: proc },
        { id: 'b3', kind: 'text' as const, text: '开始绘制' },
      ],
      timestamp: 0,
      status: 'streaming' as const,
    };
    const partial = rewindTurnText(turn, 2);
    expect(partial.text).toBe('先读画布。\n\n开始');
    expect(partial.blocks?.map((b) => b.id)).toEqual(['b1', 'b2', 'b3']);
    // Dropping more than the last text block removes it and continues into earlier text.
    const across = rewindTurnText(turn, 5);
    expect(across.text).toBe('先读画布');
    expect(across.blocks?.map((b) => b.id)).toEqual(['b1', 'b2']);
  });

  it('fits attached images into the longest-side limit without upscaling', () => {
    expect(fitImageSize(4000, 3000, 1600)).toEqual({ width: 1600, height: 1200 });
    expect(fitImageSize(900, 3600, 1600)).toEqual({ width: 400, height: 1600 });
    expect(fitImageSize(800, 600, 1600)).toEqual({ width: 800, height: 600 });
    // Extreme aspect ratios never collapse to a zero-pixel side.
    expect(fitImageSize(10000, 2, 160)).toEqual({ width: 160, height: 1 });
  });
});

describe('outline tree grouping', () => {
  const setup = () => {
    const engine = new CanvasEngine({ docId: 'doc_outline_group', tenantId: 'tnt_default', actorId: 'usr_local', clientId: 'clt_test' });
    const up = (id: string, type: 'group' | 'shape', fields: Record<string, unknown>) => ({
      kind: 'upsert_element' as const,
      elementId: id,
      elementType: type,
      fields,
    });
    engine.applyLocalMutations(
      [
        up('elm_outer', 'group', { x: 0, y: 0, width: 400, height: 300, zIndex: 'a1' }),
        up('elm_inner', 'group', { x: 20, y: 60, width: 200, height: 150, parentId: 'elm_outer', zIndex: 'a2' }),
        up('elm_member', 'shape', { x: 40, y: 100, width: 100, height: 60, parentId: 'elm_inner', zIndex: 'a3' }),
        up('elm_loose', 'shape', { x: 700, y: 500, width: 100, height: 60, zIndex: 'a0' }),
      ],
      'seed',
    );
    return engine;
  };

  it('moving into a group grows the container chain and lifts the element above its group', () => {
    const engine = setup();
    expect(moveElementsIntoGroup(engine, ['elm_loose'], 'elm_inner')).toEqual(['elm_loose']);
    const loose = engine.elements.get('elm_loose')!;
    const inner = engine.elements.get('elm_inner')!;
    const outer = engine.elements.get('elm_outer')!;
    expect(loose.parentId).toBe('elm_inner');
    expect(loose.zIndex > inner.zIndex).toBe(true);
    for (const c of [inner, outer]) {
      expect(c.x + c.width).toBeGreaterThanOrEqual(loose.x + loose.width);
      expect(c.y + c.height).toBeGreaterThanOrEqual(loose.y + loose.height);
    }
    // A group can never move into its own subtree.
    expect(moveElementsIntoGroup(engine, ['elm_outer'], 'elm_inner')).toEqual([]);
  });

  it('moving out and ungrouping go one level up instead of to the root', () => {
    const engine = setup();
    moveElementsOutOfGroup(engine, ['elm_member']);
    expect(engine.elements.get('elm_member')!.parentId).toBe('elm_outer');

    const engine2 = setup();
    ungroupSelectedElement(engine2, 'elm_inner');
    expect(engine2.elements.get('elm_inner')).toSatisfy((el: { isDeleted?: boolean } | undefined) => !el || el.isDeleted === true);
    expect(engine2.elements.get('elm_member')!.parentId).toBe('elm_outer');
  });
});

describe('retrying a message with images', () => {
  it('resends the full images, and refuses when only thumbnails survived a reload', () => {
    const full = { thumbUrl: 'data:image/jpeg;base64,t1', dataUrl: 'data:image/jpeg;base64,f1' };
    const again = imagesForRetry([full, { thumbUrl: 'data:image/jpeg;base64,t2', dataUrl: 'data:image/jpeg;base64,f2' }]);
    expect(again?.map((i) => i.dataUrl)).toEqual(['data:image/jpeg;base64,f1', 'data:image/jpeg;base64,f2']);
    expect(new Set(again?.map((i) => i.id)).size).toBe(2);
    expect(imagesForRetry(undefined)).toEqual([]);
    expect(imagesForRetry([full, { thumbUrl: 'data:image/jpeg;base64,t2' }])).toBeNull();
  });
});

describe('connected edge dynamic ports on node drag', () => {
  it('quick-spawned nodes keep floating_auto ports and re-anchor cleanly when dragged side-by-side', () => {
    const engine = new CanvasEngine({ docId: 'doc_drag_quick', tenantId: 'tnt_default', actorId: 'usr_local', clientId: 'clt_test' });
    const src = createShapeElement(engine, 'cylinder', 100, 120, 180, 84, '核心数据库');
    engine.applyLocalMutations(
      [{ kind: 'upsert_element', elementId: src.id, elementType: 'shape', fields: flattenElementFields(src) }],
      'seed',
    );
    const spawned = quickSpawnConnectedNode(engine, src.id, 'bottom')!;
    expect(spawned).toBeTruthy();

    const edge = [...engine.elements.values()].find((e) => e.type === 'edge' && !e.isDeleted)!;
    expect((edge.props['sourcePort'] as PortAnchor).mode).toBe('floating_auto');
    expect((edge.props['sourcePort'] as PortAnchor).side).toBe('bottom');
    expect((edge.props['targetPort'] as PortAnchor).side).toBe('top');

    // Simulate dragging spawned node to the right of source node (horizontally aligned)
    const dstLive = engine.elements.get(spawned.id)!;
    dstLive.x = 380;
    dstLive.y = 120;
    updateConnectedEdgesLivePreview(engine, [edge.id]);
    const livePoly = [
      edge.props['sourcePoint'] as { x: number; y: number },
      ...(edge.props['waypoints'] as Array<{ x: number; y: number }>),
      edge.props['targetPoint'] as { x: number; y: number },
    ];
    expect(livePoly[0].x).toBeCloseTo(280, 1); // right edge of src (100 + 180)
    expect(livePoly[livePoly.length - 1].x).toBeCloseTo(380, 1); // left edge of dst
    expect(
      countPolylinePenetrations(livePoly, [
        rectToObstacleBox({ id: src.id, x: 100, y: 120, width: 180, height: 84 }),
        rectToObstacleBox({ id: dstLive.id, x: 380, y: 120, width: dstLive.width, height: dstLive.height }),
      ]),
    ).toBe(0);

    // Commit reroute on drop
    const muts = buildConnectedEdgeRerouteMutations(engine, new Set([dstLive.id]));
    engine.applyLocalMutations(muts, 'reroute');
    const committed = engine.elements.get(edge.id)!;
    expect((committed.props['sourcePort'] as PortAnchor).side).toBe('right');
    expect((committed.props['targetPort'] as PortAnchor).side).toBe('left');
  });

  it('auto-unlocks stale legacy opposite-side locks on drag while preserving deliberate same-side loops', () => {
    const engine = new CanvasEngine({ docId: 'doc_drag_legacy', tenantId: 'tnt_default', actorId: 'usr_local', clientId: 'clt_test' });
    const a = createShapeElement(engine, 'cylinder', 100, 120, 180, 84, 'A');
    const b = createShapeElement(engine, 'cylinder', 100, 320, 180, 84, 'B');
    engine.applyLocalMutations(
      [
        { kind: 'upsert_element', elementId: a.id, elementType: 'shape', fields: flattenElementFields(a) },
        { kind: 'upsert_element', elementId: b.id, elementType: 'shape', fields: flattenElementFields(b) },
      ],
      'seed',
    );
    const legacyOpposite = createEdgeBetweenNodes(engine, a.id, b.id, '', 'bottom', 'top')!;
    const deliberateLoop = createEdgeBetweenNodes(engine, a.id, b.id, '', 'right', 'right')!;
    engine.applyLocalMutations(
      [
        { kind: 'upsert_element', elementId: legacyOpposite.id, elementType: 'edge', fields: flattenElementFields(legacyOpposite) },
        { kind: 'upsert_element', elementId: deliberateLoop.id, elementType: 'edge', fields: flattenElementFields(deliberateLoop) },
      ],
      'edges',
    );

    // Move B beside A
    const bEl = engine.elements.get(b.id)!;
    bEl.x = 380;
    bEl.y = 120;
    updateConnectedEdgesLivePreview(engine, [legacyOpposite.id, deliberateLoop.id]);
    const muts = buildConnectedEdgeRerouteMutations(engine, new Set([b.id]));
    engine.applyLocalMutations(muts, 'reroute');

    const oppAfter = engine.elements.get(legacyOpposite.id)!;
    expect((oppAfter.props['sourcePort'] as PortAnchor).mode).toBe('floating_auto');
    expect((oppAfter.props['sourcePort'] as PortAnchor).side).toBe('right');
    expect((oppAfter.props['targetPort'] as PortAnchor).side).toBe('left');

    const loopAfter = engine.elements.get(deliberateLoop.id)!;
    expect((loopAfter.props['sourcePort'] as PortAnchor).mode).toBe('side_locked');
    expect((loopAfter.props['sourcePort'] as PortAnchor).side).toBe('right');
    expect((loopAfter.props['targetPort'] as PortAnchor).side).toBe('right');
  });
});

describe('floating selection bar clearance above rotate handle', () => {
  it('places the bar strictly above the rotate badge and top port when room exists, and flips below near the top edge', () => {
    const barHeight = 42;
    // Normal center-of-stage node: top at 300, top port at 250 (topmostHandleY = 244)
    const normal = computeFloatingBarPosition({
      screenMinX: 400,
      screenMaxX: 560,
      screenMinY: 300,
      screenMaxY: 420,
      topmostHandleY: 244,
      bottommostHandleY: 441,
      stageW: 1200,
      stageH: 800,
      barWidth: 380,
      barHeight,
    });
    expect(normal.top + barHeight).toBeLessThanOrEqual(244 - 14);

    // Near top edge of viewport: aboveTop would be < 12, so it flips cleanly below the node
    const nearTop = computeFloatingBarPosition({
      screenMinX: 400,
      screenMaxX: 560,
      screenMinY: 90,
      screenMaxY: 210,
      topmostHandleY: 34,
      bottommostHandleY: 231,
      stageW: 1200,
      stageH: 800,
      barWidth: 380,
      barHeight,
    });
    expect(nearTop.top).toBeGreaterThanOrEqual(231 + 14);
  });
});

describe('node inner text padding layout & normalization', () => {
  it('resolves uniform and per-side padding, applies to computedTextLayout, and preserves values for Go', () => {
    const engine = new CanvasEngine({
      docId: 'doc_text_pad',
      tenantId: 'tnt_default',
      actorId: 'usr_local',
      clientId: 'clt_test',
    });
    const el = createShapeElement(engine, 'rounded_rect', 100, 100, 200, 100, '内部文字边距测试');
    el.label = {
      ...el.label!,
      padding: 8,
      paddingTop: 24,
      paddingRight: 16,
      paddingBottom: 0,
      paddingLeft: 20,
    };

    expect(resolveLabelPadding(el)).toEqual({ top: 24, right: 16, bottom: 0, left: 20 });

    const laid = buildElementWithLayout(engine, el);
    expect(laid.computedTextLayout?.boxWidth).toBe(200 - 20 - 16);
    expect(laid.computedTextLayout?.boxHeight).toBe(100 - 24 - 0);

    const normalized = normalizeSceneForGo({
      schemaVersion: 1,
      docId: 'doc_text_pad',
      renderStyle: 'formal',
      theme: 'light',
      elements: { [laid.id]: laid },
    });
    const normLabel = normalized.elements[laid.id]?.label;
    expect(normLabel?.paddingTop).toBe(24);
    expect(normLabel?.paddingRight).toBe(16);
    expect(normLabel?.paddingBottom).toBe(0);
    expect(normLabel?.paddingLeft).toBe(20);
  });
});
