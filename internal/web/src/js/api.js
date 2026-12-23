/* The page's side of the server: every call goes to ./api/ on the address
 * the page was loaded from, so a reverse proxy can mount it anywhere.
 *
 * A server with API keys wants one with each call. The page takes it from
 * ?key= once (kept for the tab, and taken out of the address so a shared
 * link does not carry it), or asks for it when a call is refused. */

import { stringify } from "./ojson.js";

const KEY = "dcide.key";
const listeners = { auth: new Set() };

export function adoptKeyFromURL() {
    try {
        const url = new URL(location.href);
        const key = url.searchParams.get("key");
        if (key) {
            sessionStorage.setItem(KEY, key);
            url.searchParams.delete("key");
            history.replaceState(null, "", url.toString());
        }
    } catch {
        /* not in a browser */
    }
}

export function setKey(key) {
    if (key) sessionStorage.setItem(KEY, key);
    else sessionStorage.removeItem(KEY);
}

function key() {
    try {
        return sessionStorage.getItem(KEY) || "";
    } catch {
        return "";
    }
}

/* onAuth is called when the server refuses the key; it returns a promise
 * of whether to try again. */
export function onAuth(f) {
    listeners.auth.add(f);
}

export class APIError extends Error {
    constructor(message, status, body) {
        super(message);
        this.status = status;
        this.body = body || {};
    }
}

function url(path) {
    return new URL(`api/${path}`, document.baseURI).toString();
}

/* call sends a request; body is JSON unless it is a Blob. */
export async function call(path, { method, body, signal, raw = false } = {}) {
    for (let attempt = 0; ; attempt++) {
        const headers = {};
        const k = key();
        if (k) headers.Authorization = `Bearer ${k}`;
        let payload;
        if (body instanceof Blob) {
            payload = body;
            headers["Content-Type"] = "application/octet-stream";
        } else if (body !== undefined) {
            payload = stringify(body);
            headers["Content-Type"] = "application/json";
        }
        const resp = await fetch(url(path), { method: method || (body === undefined ? "GET" : "POST"), headers, body: payload, signal });
        if (resp.status === 401 && attempt < 3) {
            let again = false;
            for (const f of listeners.auth) again = (await f()) || again;
            if (again) continue;
        }
        if (!resp.ok) {
            let b = {};
            try {
                b = await resp.json();
            } catch {
                /* not JSON */
            }
            throw new APIError(b.error || b.detail || `${resp.status} ${resp.statusText}`, resp.status, b);
        }
        if (raw) return resp;
        if (resp.status === 204) return null;
        const ct = resp.headers.get("Content-Type") || "";
        return ct.includes("json") ? resp.json() : resp.text();
    }
}

/* lines reads a newline-delimited JSON response, an object at a time. */
export async function* lines(resp, read = JSON.parse) {
    const reader = resp.body.getReader();
    const dec = new TextDecoder();
    let buf = "";
    for (;;) {
        const { value, done } = await reader.read();
        if (value) buf += dec.decode(value, { stream: true });
        let i;
        while ((i = buf.indexOf("\n")) >= 0) {
            const line = buf.slice(0, i).trim();
            buf = buf.slice(i + 1);
            if (line) yield read(line);
        }
        if (done) break;
    }
    if (buf.trim()) yield read(buf);
}

/* stream posts body and calls each with every object the server sends,
 * in order: an async each is awaited before the next. */
export async function stream(path, body, each, signal) {
    const resp = await call(path, { body, signal, raw: true });
    for await (const obj of lines(resp)) await each(obj);
}

/* askStream is POST ask with its progress: onProgress gets each snapshot,
 * and it resolves to the answer, or throws as call would. */
export async function askStream(body, signal, onProgress) {
    let result = null;
    await stream("ask", { ...body, stream: true }, (m) => {
        if (m.progress) onProgress?.(m.progress);
        else if (m.error) throw new APIError(m.error, m.status || 500, m);
        else if (m.result) result = m.result;
    }, signal);
    if (!result) throw new APIError("the server stopped answering", 502);
    return result;
}

/* Uploaded files, by the Blob: a file is sent once, and named by its id
 * after. A server that lost it (restarted, or out of room) says 410, and
 * it is sent again. */
const uploaded = new WeakMap();

/* A folder's files are sent a few at a time. */
const SENDING = 4;
let sending = 0;
const waiting = [];

async function inTurn(f) {
    if (sending >= SENDING) await new Promise((go) => waiting.push(go));
    else sending++;
    try {
        return await f();
    } finally {
        if (waiting.length) waiting.shift()();
        else sending--;
    }
}

export async function upload(blob, name, signal) {
    const known = uploaded.get(blob);
    if (known) return known;
    const p = inTurn(() => call(`media?name=${encodeURIComponent(name || blob.name || "file")}`, { body: blob, signal })).catch((e) => {
        uploaded.delete(blob);
        throw e;
    });
    uploaded.set(blob, p);
    return p;
}

export function forgetUpload(blob) {
    uploaded.delete(blob);
}

/* withMedia runs f, sending files again when the server lost one: f is
 * called with a function that uploads a blob and gives its id. */
export async function withMedia(f) {
    for (let attempt = 0; ; attempt++) {
        const lost = [];
        const id = async (blob, name) => {
            const m = await upload(blob, name);
            lost.push([m.id, blob]);
            return m.id;
        };
        try {
            return await f(id);
        } catch (e) {
            if (e instanceof APIError && e.status === 410 && attempt < 2) {
                for (const [mid, blob] of lost) if (!e.body.media || e.body.media === mid) forgetUpload(blob);
                continue;
            }
            throw e;
        }
    }
}
