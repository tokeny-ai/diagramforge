import type { PendingOpRecord, SceneDocument } from '@canvas-engine/index.ts';

const DB_NAME = 'dfg_local_v1';
const DB_VERSION = 1;

interface DocCacheRecord {
  key: string; // `${tenantId}::${docId}`
  tenantId: string;
  docId: string;
  scene: SceneDocument;
  updatedAt: number;
}

const memoryDocs = new Map<string, DocCacheRecord>();
const memoryPrefs = new Map<string, unknown>();
const memoryPending = new Map<string, PendingOpRecord>();
let idbDegraded = false;
let dbPromise: Promise<IDBDatabase | null> | null = null;

export function isIdbDegraded(): boolean {
  return idbDegraded;
}

function openDb(): Promise<IDBDatabase | null> {
  if (idbDegraded || typeof indexedDB === 'undefined') {
    idbDegraded = true;
    return Promise.resolve(null);
  }
  if (dbPromise) return dbPromise;

  dbPromise = new Promise((resolve) => {
    try {
      const req = indexedDB.open(DB_NAME, DB_VERSION);
      req.onupgradeneeded = () => {
        const db = req.result;
        if (!db.objectStoreNames.contains('docs_cache')) {
          db.createObjectStore('docs_cache', { keyPath: 'key' });
        }
        if (!db.objectStoreNames.contains('pending_ops')) {
          db.createObjectStore('pending_ops', { keyPath: 'localOpId' });
        }
        if (!db.objectStoreNames.contains('user_prefs')) {
          db.createObjectStore('user_prefs', { keyPath: 'key' });
        }
        if (!db.objectStoreNames.contains('icon_bitmap_meta')) {
          db.createObjectStore('icon_bitmap_meta', { keyPath: 'ref' });
        }
      };
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => {
        idbDegraded = true;
        resolve(null);
      };
    } catch {
      idbDegraded = true;
      resolve(null);
    }
  });
  return dbPromise;
}

export async function saveCachedScene(tenantId: string, docId: string, scene: SceneDocument): Promise<void> {
  const rec: DocCacheRecord = {
    key: `${tenantId}::${docId}`,
    tenantId,
    docId,
    scene,
    updatedAt: Date.now(),
  };
  memoryDocs.set(rec.key, rec);
  const db = await openDb();
  if (!db) return;
  try {
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction('docs_cache', 'readwrite');
      tx.objectStore('docs_cache').put(rec);
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error);
    });
  } catch {
    idbDegraded = true;
  }
}

export async function loadCachedScene(tenantId: string, docId: string): Promise<SceneDocument | null> {
  const key = `${tenantId}::${docId}`;
  const mem = memoryDocs.get(key);
  if (mem) return mem.scene;
  const db = await openDb();
  if (!db) return null;
  try {
    const rec = await new Promise<DocCacheRecord | undefined>((resolve, reject) => {
      const tx = db.transaction('docs_cache', 'readonly');
      const req = tx.objectStore('docs_cache').get(key);
      req.onsuccess = () => resolve(req.result as DocCacheRecord | undefined);
      req.onerror = () => reject(req.error);
    });
    return rec?.scene ?? null;
  } catch {
    return null;
  }
}

export async function enqueuePendingOp(record: PendingOpRecord): Promise<void> {
  memoryPending.set(record.localOpId, record);
  const db = await openDb();
  if (!db) return;
  try {
    await new Promise<void>((resolve, reject) => {
      const tx = db.transaction('pending_ops', 'readwrite');
      tx.objectStore('pending_ops').put(record);
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error);
    });
  } catch {
    idbDegraded = true;
  }
}

export async function removePendingOp(localOpId: string): Promise<void> {
  memoryPending.delete(localOpId);
  const db = await openDb();
  if (!db) return;
  try {
    await new Promise<void>((resolve) => {
      const tx = db.transaction('pending_ops', 'readwrite');
      tx.objectStore('pending_ops').delete(localOpId);
      tx.oncomplete = () => resolve();
      tx.onerror = () => resolve();
    });
  } catch {
    // ignore
  }
}

export async function clearPendingOpsForDoc(tenantId: string, docId: string): Promise<void> {
  for (const [k, v] of memoryPending.entries()) {
    if (v.tenantId === tenantId && v.docId === docId) {
      memoryPending.delete(k);
    }
  }
  const db = await openDb();
  if (!db) return;
  try {
    await new Promise<void>((resolve) => {
      const tx = db.transaction('pending_ops', 'readwrite');
      const store = tx.objectStore('pending_ops');
      const req = store.getAll();
      req.onsuccess = () => {
        const rows = (req.result as PendingOpRecord[]) || [];
        for (const r of rows) {
          if (r.tenantId === tenantId && r.docId === docId) {
            store.delete(r.localOpId);
          }
        }
      };
      tx.oncomplete = () => resolve();
      tx.onerror = () => resolve();
    });
  } catch {
    // ignore
  }
}

export async function listPendingOps(tenantId: string, docId: string): Promise<PendingOpRecord[]> {
  const out: PendingOpRecord[] = [];
  for (const r of memoryPending.values()) {
    if (r.tenantId === tenantId && r.docId === docId) out.push(r);
  }
  const db = await openDb();
  if (!db) return out.sort((a, b) => a.createdAt - b.createdAt);
  try {
    const all = await new Promise<PendingOpRecord[]>((resolve, reject) => {
      const tx = db.transaction('pending_ops', 'readonly');
      const req = tx.objectStore('pending_ops').getAll();
      req.onsuccess = () => resolve((req.result as PendingOpRecord[]) || []);
      req.onerror = () => reject(req.error);
    });
    return all
      .filter((r) => r.tenantId === tenantId && r.docId === docId)
      .sort((a, b) => a.createdAt - b.createdAt);
  } catch {
    return out.sort((a, b) => a.createdAt - b.createdAt);
  }
}

export async function clearTenantLocalCache(tenantId: string): Promise<void> {
  for (const [k, v] of memoryDocs.entries()) {
    if (v.tenantId === tenantId) memoryDocs.delete(k);
  }
  for (const [k, v] of memoryPending.entries()) {
    if (v.tenantId === tenantId) memoryPending.delete(k);
  }
  const db = await openDb();
  if (!db) return;
  try {
    const tx = db.transaction(['docs_cache', 'pending_ops'], 'readwrite');
    const docsStore = tx.objectStore('docs_cache');
    const opsStore = tx.objectStore('pending_ops');
    const docsReq = docsStore.getAll();
    docsReq.onsuccess = () => {
      const rows = (docsReq.result as DocCacheRecord[]) || [];
      for (const r of rows) {
        if (r.tenantId === tenantId) docsStore.delete(r.key);
      }
    };
    const opsReq = opsStore.getAll();
    opsReq.onsuccess = () => {
      const rows = (opsReq.result as PendingOpRecord[]) || [];
      for (const r of rows) {
        if (r.tenantId === tenantId) opsStore.delete(r.localOpId);
      }
    };
  } catch {
    // ignore
  }
}

export async function getUserPref<T>(key: string, fallback: T): Promise<T> {
  if (memoryPrefs.has(key)) return memoryPrefs.get(key) as T;
  const db = await openDb();
  if (!db) {
    try {
      const raw = localStorage.getItem(`dfg_pref_${key}`);
      return raw ? (JSON.parse(raw) as T) : fallback;
    } catch {
      return fallback;
    }
  }
  try {
    const rec = await new Promise<{ key: string; value: T } | undefined>((resolve) => {
      const tx = db.transaction('user_prefs', 'readonly');
      const req = tx.objectStore('user_prefs').get(key);
      req.onsuccess = () => resolve(req.result as { key: string; value: T } | undefined);
      req.onerror = () => resolve(undefined);
    });
    return rec ? rec.value : fallback;
  } catch {
    return fallback;
  }
}

export async function setUserPref<T>(key: string, value: T): Promise<void> {
  memoryPrefs.set(key, value);
  try {
    localStorage.setItem(`dfg_pref_${key}`, JSON.stringify(value));
  } catch {
    // ignore
  }
  const db = await openDb();
  if (!db) return;
  try {
    const tx = db.transaction('user_prefs', 'readwrite');
    tx.objectStore('user_prefs').put({ key, value });
  } catch {
    // ignore
  }
}
