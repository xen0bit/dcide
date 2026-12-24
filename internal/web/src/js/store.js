/* What the page keeps lives in this browser: IndexedDB for flows, test
 * sets, saved asks, run history and the files they name, localStorage for
 * preferences. Nothing of it is sent to the server to keep. Storage is per
 * browser and per address: http://127.0.0.1:8080 and http://localhost:8080
 * are two stores. */

const DB = "dcide";
const VERSION = 1;
export const STORES = ["flows", "tests", "history", "saved", "blobs", "reports"];

let dbp = null;
const memory = new Map(STORES.map((s) => [s, new Map()]));

function open() {
    if (dbp) return dbp;
    if (typeof indexedDB === "undefined") return (dbp = Promise.resolve(null));
    dbp = new Promise((resolve) => {
        const req = indexedDB.open(DB, VERSION);
        req.onupgradeneeded = () => {
            const db = req.result;
            for (const s of STORES) if (!db.objectStoreNames.contains(s)) db.createObjectStore(s);
        };
        req.onsuccess = () => resolve(req.result);
        req.onerror = () => resolve(null); // private browsing: keep it in memory
    });
    return dbp;
}

function wrap(req) {
    return new Promise((resolve, reject) => {
        req.onsuccess = () => resolve(req.result);
        req.onerror = () => reject(req.error);
    });
}

async function tx(store, mode, f) {
    const db = await open();
    if (!db) return f(null, memory.get(store));
    return f(db.transaction(store, mode).objectStore(store), null);
}

export const get = (store, key) => tx(store, "readonly", (os, mem) => (os ? wrap(os.get(key)) : mem.get(key)));
export const put = (store, key, value) => tx(store, "readwrite", (os, mem) => (os ? wrap(os.put(value, key)) : mem.set(key, value)));
export const del = (store, key) => tx(store, "readwrite", (os, mem) => (os ? wrap(os.delete(key)) : mem.delete(key)));
export const keys = (store) => tx(store, "readonly", (os, mem) => (os ? wrap(os.getAllKeys()) : [...mem.keys()]));
export const all = (store) => tx(store, "readonly", (os, mem) => (os ? wrap(os.getAll()) : [...mem.values()]));
export const count = (store) => tx(store, "readonly", (os, mem) => (os ? wrap(os.count()) : mem.size));
export const clear = (store) => tx(store, "readwrite", (os, mem) => (os ? wrap(os.clear()) : mem.clear()));

/* clearAll removes everything this page keeps, preferences included. */
export async function clearAll() {
    for (const s of STORES) await clear(s);
    try {
        for (const k of Object.keys(localStorage)) if (k.startsWith("dcide.")) localStorage.removeItem(k);
    } catch {
        /* no localStorage */
    }
}

/* Files are kept by their content's hash, so a file named by several runs
 * and tests is kept once. */
export async function hashBlob(blob) {
    const buf = await blob.arrayBuffer();
    const d = await crypto.subtle.digest("SHA-256", buf);
    return [...new Uint8Array(d)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

export async function putBlob(blob, name) {
    const hash = await hashBlob(blob);
    if (!(await get("blobs", hash))) await put("blobs", hash, { hash, name, type: blob.type || "", blob, size: blob.size });
    return hash;
}

export async function getBlob(hash) {
    const rec = await get("blobs", hash);
    if (!rec) return null;
    const b = rec.blob;
    return b instanceof File ? b : new File([b], rec.name, { type: rec.type });
}

/* removeUnusedBlobs drops files nothing kept names any more. */
export async function removeUnusedBlobs() {
    const used = new Set();
    const mark = (ins) => (ins || []).forEach((i) => i && i.blob && used.add(i.blob));
    const markFlow = (f) => {
        mark(f?.inputs);
        Object.values(f?.subflows || {}).forEach(markFlow);
    };
    for (const f of await all("flows")) markFlow(f.flow);
    for (const t of await all("tests")) for (const c of t.cases || []) mark(c.inputs);
    for (const r of await all("history")) mark(r.inputs);
    for (const s of await all("saved")) mark(s.blobs);
    for (const k of await keys("blobs")) if (!used.has(k)) await del("blobs", k);
}

/* Preferences, in localStorage. */
const PREFS = "dcide.prefs";
export const defaultPrefs = { theme: "system", threshold: 0.5, minFrameSide: 0, jobs: 2, everyRun: false, logOpen: false };

export function prefs() {
    try {
        return { ...defaultPrefs, ...JSON.parse(localStorage.getItem(PREFS) || "{}") };
    } catch {
        return { ...defaultPrefs };
    }
}

export function setPrefs(p) {
    try {
        localStorage.setItem(PREFS, JSON.stringify({ ...prefs(), ...p }));
    } catch {
        /* no localStorage */
    }
}

/* HistoryKeep is how many runs the history keeps, as the window's does. */
export const HistoryKeep = 2000;

export async function keepRun(run) {
    await put("history", run.id, run);
    const ks = await keys("history");
    if (ks.length > HistoryKeep) {
        ks.sort();
        for (const k of ks.slice(0, ks.length - HistoryKeep)) await del("history", k);
    }
}
