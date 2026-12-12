import { create } from 'zustand';
import type { AgentStepTrace } from '@/lib/types.ts';

export interface ChatTurnStats {
  added: number;
  updated: number;
  removed: number;
}

export interface AIUsageMeta {
  model?: string;
  promptTokens?: number;
  completionTokens?: number;
  totalTokens?: number;
  latencyMs?: number;
}

export type AgentProcessKind = 'thinking' | 'tool' | 'canvas_step' | 'verify' | 'repair';

export interface AgentProcessItem {
  id: string;
  kind: AgentProcessKind;
  title: string;
  subtitle?: string;
  status: 'running' | 'done' | 'warning' | 'error';
  bodyText?: string; // e.g. streamed reasoning_content
  chips?: string[]; // e.g. newly drawn node labels
  issues?: string[]; // e.g. quality issues caught & repaired
  addedCount?: number;
  updatedCount?: number;
  score?: number;
  startedAt?: number;
  durationMs?: number;
}

export type AgentTimelineBlock =
  | { id: string; kind: 'text'; text: string }
  | { id: string; kind: 'process'; item: AgentProcessItem };

/** An image the user attached to a message. */
export interface AgentTurnImage {
  /** Small JPEG data URL (longest side 160 px); the only part persisted to localStorage. */
  thumbUrl: string;
  /** Full image as sent to the model; kept in memory only, so absent after a reload. */
  dataUrl?: string;
}

export interface AgentChatTurn {
  id: string;
  role: 'user' | 'assistant';
  text: string;
  images?: AgentTurnImage[];
  scope?: 'patch' | 'generate' | 'audit' | 'beautify';
  engine?: string;
  agentMode?: string;
  providerName?: string;
  processItems?: AgentProcessItem[];
  blocks?: AgentTimelineBlock[];
  steps?: AgentStepTrace[];
  stats?: ChatTurnStats;
  usage?: AIUsageMeta;
  committedTxId?: string | null;
  undone?: boolean;
  errorCode?: string;
  timestamp: number;
  status: 'streaming' | 'done' | 'aborted' | 'error';
}

export interface AgentSessionRecord {
  id: string;
  title: string;
  docId?: string;
  createdAt: number;
  updatedAt: number;
  turns: AgentChatTurn[];
}

interface PersistedSessionBucket {
  sessions: AgentSessionRecord[];
  openTabIds: string[];
  activeSessionId: string;
}

const STORAGE_PREFIX = 'dfg_agent_sessions_v2:';
const MAX_STORED_SESSIONS = 30;
const MAX_STORED_TURNS_PER_SESSION = 40;

function makeId(prefix: string): string {
  return `${prefix}_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 7)}`;
}

export function deriveSessionTitle(firstPrompt: string): string {
  const cleaned = firstPrompt.replace(/\s+/g, ' ').trim();
  if (!cleaned) return '新对话';
  return cleaned.length > 18 ? `${cleaned.slice(0, 18)}…` : cleaned;
}

export function formatRelativeSessionTime(ts: number, now = Date.now()): string {
  const diffSec = Math.max(0, Math.floor((now - ts) / 1000));
  if (diffSec < 45) return '刚刚';
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) return `${diffMin} 分钟前`;
  const diffHr = Math.floor(diffMin / 60);
  if (diffHr < 24) return `${diffHr} 小时前`;
  const diffDay = Math.floor(diffHr / 24);
  if (diffDay === 1) return '昨天';
  if (diffDay < 7) return `${diffDay} 天前`;
  const d = new Date(ts);
  return `${d.getMonth() + 1}/${d.getDate()}`;
}

function createBlankSession(docId?: string, title = '新对话'): AgentSessionRecord {
  const now = Date.now();
  return {
    id: makeId('ses'),
    title,
    docId,
    createdAt: now,
    updatedAt: now,
    turns: [],
  };
}

function mergeProcessItem(prev: AgentProcessItem, next: AgentProcessItem): AgentProcessItem {
  const merged: AgentProcessItem = { ...prev, ...next };
  if (next.subtitle === '') {
    merged.subtitle = undefined;
  } else if (next.subtitle === undefined && 'subtitle' in next) {
    merged.subtitle = undefined;
  } else if (next.status !== 'running' && prev.status === 'running' && next.subtitle === undefined) {
    merged.subtitle = undefined;
  }
  return merged;
}

function finalizeProcessItem(
  item: AgentProcessItem,
  outcome: 'done' | 'error' = 'done',
): AgentProcessItem {
  if (item.status !== 'running') {
    if (item.subtitle === '正在流式生成结构...' || item.subtitle === '读取画布结构中...') {
      return { ...item, subtitle: undefined };
    }
    return item;
  }
  return {
    ...item,
    status: outcome,
    subtitle: undefined,
  };
}

function finalizeTurnItems(
  turn: AgentChatTurn,
  outcome: 'done' | 'error' = 'done',
): AgentChatTurn {
  const processItems = turn.processItems?.map((p) => finalizeProcessItem(p, outcome));
  const blocks = turn.blocks?.map((b) =>
    b.kind === 'process' ? { ...b, item: finalizeProcessItem(b.item, outcome) } : b,
  );
  return {
    ...turn,
    ...(processItems ? { processItems } : {}),
    ...(blocks ? { blocks } : {}),
  };
}

function sanitizeForStorage(bucket: PersistedSessionBucket): PersistedSessionBucket {
  const trimmedSessions = bucket.sessions.slice(0, MAX_STORED_SESSIONS).map((s) => ({
    ...s,
    turns: s.turns.slice(-MAX_STORED_TURNS_PER_SESSION).map((t) => {
      const finalized = finalizeTurnItems(t, t.status === 'error' ? 'error' : 'done');
      // Full-size images would exhaust the localStorage quota; keep thumbnails only.
      const cleaned = finalized.images
        ? { ...finalized, images: finalized.images.map(({ thumbUrl }) => ({ thumbUrl })) }
        : finalized;
      return cleaned.status === 'streaming'
        ? { ...cleaned, status: 'aborted' as const, text: cleaned.text || '对话在页面刷新时中断' }
        : cleaned;
    }),
  }));
  return {
    sessions: trimmedSessions,
    openTabIds: bucket.openTabIds.filter((id) => trimmedSessions.some((s) => s.id === id)),
    activeSessionId: bucket.activeSessionId,
  };
}

function loadBucket(scopeKey: string): PersistedSessionBucket {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      const raw = window.localStorage.getItem(STORAGE_PREFIX + scopeKey);
      if (raw) {
        const parsed = JSON.parse(raw) as Partial<PersistedSessionBucket>;
        if (Array.isArray(parsed.sessions) && parsed.sessions.length > 0) {
          const sessions = parsed.sessions.filter(
            (s): s is AgentSessionRecord =>
              Boolean(s && typeof s.id === 'string' && Array.isArray(s.turns)),
          );
          if (sessions.length > 0) {
            const validIds = new Set(sessions.map((s) => s.id));
            const openTabIds = Array.isArray(parsed.openTabIds)
              ? parsed.openTabIds.filter((id) => validIds.has(id))
              : [];
            const ensuredTabs = openTabIds.length > 0 ? openTabIds : [sessions[0].id];
            const activeSessionId =
              parsed.activeSessionId && validIds.has(parsed.activeSessionId)
                ? parsed.activeSessionId
                : ensuredTabs[0];
            return sanitizeForStorage({
              sessions,
              openTabIds: ensuredTabs.includes(activeSessionId)
                ? ensuredTabs
                : [activeSessionId, ...ensuredTabs],
              activeSessionId,
            });
          }
        }
      }
    }
  } catch {
    // Ignore storage parse failure
  }
  const initial = createBlankSession();
  return {
    sessions: [initial],
    openTabIds: [initial.id],
    activeSessionId: initial.id,
  };
}

function saveBucket(scopeKey: string, bucket: PersistedSessionBucket): void {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      window.localStorage.setItem(
        STORAGE_PREFIX + scopeKey,
        JSON.stringify(sanitizeForStorage(bucket)),
      );
    }
  } catch {
    // Ignore quota exceeded
  }
}

export interface AgentSessionStoreState {
  scopeKey: string;
  sessions: AgentSessionRecord[];
  openTabIds: string[];
  activeSessionId: string;
  streamingSessionId: string | null;

  bindScope: (scopeKey: string) => void;
  setStreamingSession: (sessionId: string | null) => void;
  createSession: (docId?: string, title?: string) => string;
  switchSession: (sessionId: string) => void;
  closeTab: (sessionId: string) => void;
  deleteSession: (sessionId: string) => void;
  renameSession: (sessionId: string, title: string) => void;
  clearSessionTurns: (sessionId: string) => void;
  branchSessionFromTurn: (sessionId: string, upToTurnId: string) => string | null;
  appendTurn: (
    sessionId: string,
    turn: Omit<AgentChatTurn, 'id' | 'timestamp'> & { id?: string; timestamp?: number },
  ) => string;
  patchTurn: (
    sessionId: string,
    turnId: string,
    updater: (prev: AgentChatTurn) => AgentChatTurn,
  ) => void;
  appendTurnTextDelta: (sessionId: string, turnId: string, delta: string) => void;
  upsertProcessItem: (sessionId: string, turnId: string, item: AgentProcessItem) => void;
  finalizeTurnRunningItems: (
    sessionId: string,
    turnId: string,
    outcome?: 'done' | 'error',
  ) => void;
}

const initialDefault = loadBucket('default');

export const useAgentSessionStore = create<AgentSessionStoreState>((set, get) => {
  const persist = (next: Pick<AgentSessionStoreState, 'sessions' | 'openTabIds' | 'activeSessionId'>) => {
    saveBucket(get().scopeKey, next);
  };

  return {
    scopeKey: 'default',
    sessions: initialDefault.sessions,
    openTabIds: initialDefault.openTabIds,
    activeSessionId: initialDefault.activeSessionId,
    streamingSessionId: null,

    bindScope: (rawKey) => {
      const key = (rawKey || 'default').trim() || 'default';
      if (get().scopeKey === key) return;
      const loaded = loadBucket(key);
      set({
        scopeKey: key,
        sessions: loaded.sessions,
        openTabIds: loaded.openTabIds,
        activeSessionId: loaded.activeSessionId,
        streamingSessionId: null,
      });
    },

    setStreamingSession: (sessionId) => set({ streamingSessionId: sessionId }),

    createSession: (docId, title) => {
      const state = get();
      // Reuse current active session if it is already completely empty and untitled
      const current = state.sessions.find((s) => s.id === state.activeSessionId);
      if (current && current.turns.length === 0 && current.title === '新对话' && !title) {
        if (docId && current.docId !== docId) {
          const sessions = state.sessions.map((s) =>
            s.id === current.id ? { ...s, docId, updatedAt: Date.now() } : s,
          );
          const next = { sessions, openTabIds: state.openTabIds, activeSessionId: state.activeSessionId };
          set(next);
          persist(next);
        }
        return current.id;
      }
      const created = createBlankSession(docId, title || '新对话');
      const sessions = [created, ...state.sessions].slice(0, MAX_STORED_SESSIONS);
      const openTabIds = [...state.openTabIds, created.id];
      const next = { sessions, openTabIds, activeSessionId: created.id };
      set(next);
      persist(next);
      return created.id;
    },

    switchSession: (sessionId) => {
      const state = get();
      if (!state.sessions.some((s) => s.id === sessionId)) return;
      const openTabIds = state.openTabIds.includes(sessionId)
        ? state.openTabIds
        : [...state.openTabIds, sessionId];
      const next = {
        sessions: state.sessions,
        openTabIds,
        activeSessionId: sessionId,
      };
      set(next);
      persist(next);
    },

    closeTab: (sessionId) => {
      const state = get();
      const target = state.sessions.find((s) => s.id === sessionId);
      // Drop empty untitled sessions when closed so history stays clean
      const dropFromHistory = Boolean(target && target.turns.length === 0 && state.sessions.length > 1);
      let sessions = dropFromHistory
        ? state.sessions.filter((s) => s.id !== sessionId)
        : state.sessions;
      let openTabIds = state.openTabIds.filter((id) => id !== sessionId);

      if (openTabIds.length === 0) {
        const fresh = createBlankSession(target?.docId);
        sessions = [fresh, ...sessions].slice(0, MAX_STORED_SESSIONS);
        openTabIds = [fresh.id];
      }

      let activeSessionId = state.activeSessionId;
      if (activeSessionId === sessionId || !openTabIds.includes(activeSessionId)) {
        const closedIdx = state.openTabIds.indexOf(sessionId);
        activeSessionId =
          openTabIds[Math.min(Math.max(0, closedIdx - 1), openTabIds.length - 1)] ?? openTabIds[0];
      }

      const next = { sessions, openTabIds, activeSessionId };
      set(next);
      persist(next);
    },

    deleteSession: (sessionId) => {
      const state = get();
      let sessions = state.sessions.filter((s) => s.id !== sessionId);
      let openTabIds = state.openTabIds.filter((id) => id !== sessionId);
      if (sessions.length === 0) {
        const fresh = createBlankSession();
        sessions = [fresh];
        openTabIds = [fresh.id];
      } else if (openTabIds.length === 0) {
        openTabIds = [sessions[0].id];
      }
      const activeSessionId = openTabIds.includes(state.activeSessionId)
        ? state.activeSessionId
        : openTabIds[0];
      const next = { sessions, openTabIds, activeSessionId };
      set(next);
      persist(next);
    },

    renameSession: (sessionId, rawTitle) => {
      const title = rawTitle.trim();
      if (!title) return;
      const state = get();
      const sessions = state.sessions.map((s) =>
        s.id === sessionId ? { ...s, title: title.slice(0, 40), updatedAt: Date.now() } : s,
      );
      const next = {
        sessions,
        openTabIds: state.openTabIds,
        activeSessionId: state.activeSessionId,
      };
      set(next);
      persist(next);
    },

    clearSessionTurns: (sessionId) => {
      const state = get();
      const sessions = state.sessions.map((s) =>
        s.id === sessionId ? { ...s, title: '新对话', turns: [], updatedAt: Date.now() } : s,
      );
      const next = {
        sessions,
        openTabIds: state.openTabIds,
        activeSessionId: state.activeSessionId,
      };
      set(next);
      persist(next);
    },

    branchSessionFromTurn: (sessionId, upToTurnId) => {
      const state = get();
      const src = state.sessions.find((s) => s.id === sessionId);
      if (!src) return null;
      const idx = src.turns.findIndex((t) => t.id === upToTurnId);
      if (idx < 0) return null;
      const branchedTurns = src.turns.slice(0, idx + 1).map((t) => ({
        ...t,
        id: makeId('turn'),
      }));
      const now = Date.now();
      const branched: AgentSessionRecord = {
        id: makeId('ses'),
        title: `${src.title.replace(/…$/, '').slice(0, 14)} · 分支`,
        docId: src.docId,
        createdAt: now,
        updatedAt: now,
        turns: branchedTurns,
      };
      const sessions = [branched, ...state.sessions].slice(0, MAX_STORED_SESSIONS);
      const openTabIds = [...state.openTabIds, branched.id];
      const next = { sessions, openTabIds, activeSessionId: branched.id };
      set(next);
      persist(next);
      return branched.id;
    },

    appendTurn: (sessionId, turnInput) => {
      const turnId = turnInput.id ?? makeId('turn');
      const ts = turnInput.timestamp ?? Date.now();
      const turn: AgentChatTurn = {
        ...turnInput,
        id: turnId,
        timestamp: ts,
      };
      const state = get();
      const sessions = state.sessions.map((s) => {
        if (s.id !== sessionId) return s;
        const isFirstUserTurn =
          turn.role === 'user' && !s.turns.some((existing) => existing.role === 'user');
        const nextTitle =
          isFirstUserTurn && (s.title === '新对话' || !s.title.trim())
            ? deriveSessionTitle(turn.text)
            : s.title;
        return {
          ...s,
          title: nextTitle,
          updatedAt: ts,
          turns: [...s.turns, turn],
        };
      });
      const next = {
        sessions,
        openTabIds: state.openTabIds,
        activeSessionId: state.activeSessionId,
      };
      set(next);
      persist(next);
      return turnId;
    },

    patchTurn: (sessionId, turnId, updater) => {
      const state = get();
      const sessions = state.sessions.map((s) => {
        if (s.id !== sessionId) return s;
        return {
          ...s,
          updatedAt: Date.now(),
          turns: s.turns.map((t) => (t.id === turnId ? updater(t) : t)),
        };
      });
      const next = {
        sessions,
        openTabIds: state.openTabIds,
        activeSessionId: state.activeSessionId,
      };
      set(next);
      if (state.streamingSessionId !== sessionId) {
        persist(next);
      } else {
        // Persist when turn transitions out of streaming
        const updatedTurn = sessions
          .find((s) => s.id === sessionId)
          ?.turns.find((t) => t.id === turnId);
        if (updatedTurn && updatedTurn.status !== 'streaming') {
          persist(next);
        }
      }
    },

    appendTurnTextDelta: (sessionId, turnId, delta) => {
      if (!delta) return;
      get().patchTurn(sessionId, turnId, (turn) => {
        const blocks = [...(turn.blocks ?? [])];
        const last = blocks[blocks.length - 1];
        let nextText = turn.text;
        if (last && last.kind === 'text') {
          blocks[blocks.length - 1] = { ...last, text: last.text + delta };
          nextText = turn.text + delta;
        } else {
          blocks.push({ id: makeId('txt'), kind: 'text', text: delta });
          nextText =
            turn.text.length > 0 && !turn.text.endsWith('\n')
              ? `${turn.text}\n\n${delta}`
              : turn.text + delta;
        }
        return { ...turn, text: nextText, blocks };
      });
    },

    upsertProcessItem: (sessionId, turnId, item) => {
      get().patchTurn(sessionId, turnId, (turn) => {
        const list = [...(turn.processItems ?? [])];
        const idx = list.findIndex((p) => p.id === item.id);
        let mergedItem = item;
        if (idx >= 0) {
          mergedItem = mergeProcessItem(list[idx], item);
          list[idx] = mergedItem;
        } else {
          mergedItem = item.subtitle === '' ? { ...item, subtitle: undefined } : item;
          list.push(mergedItem);
        }

        const blocks = [...(turn.blocks ?? [])];
        const blockIdx = blocks.findIndex(
          (b) => b.kind === 'process' && b.item.id === item.id,
        );
        if (blockIdx >= 0) {
          blocks[blockIdx] = {
            ...(blocks[blockIdx] as Extract<AgentTimelineBlock, { kind: 'process' }>),
            item: mergedItem,
          };
        } else {
          blocks.push({ id: `proc_${item.id}`, kind: 'process', item: mergedItem });
        }

        return { ...turn, processItems: list, blocks };
      });
    },

    finalizeTurnRunningItems: (sessionId, turnId, outcome = 'done') => {
      get().patchTurn(sessionId, turnId, (turn) => finalizeTurnItems(turn, outcome));
    },
  };
});
