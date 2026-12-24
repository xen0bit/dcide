/* The files a folder gives, as internal/files finds them, and the files
 * that a flow or a test set names. The page cannot ask git what a
 * repository ignores: it goes by the folders' names. A file here is an
 * item: {path, load}, its slashed path and what reads it. */

/* MAX_FILES is how many files the server keeps at once. */
export const MAX_FILES = 1000;

/* skippedDir says whether a folder of this name holds other people's code,
 * or git's own files. */
export const skippedDir = (name) => name.startsWith(".") || name === "node_modules" || name === "vendor";

const hasMeta = (s) => /[*?[\\]/.test(s);

function segment(pat) {
    const src = pat.replace(/\[([!^]?)([^\]]*)\]|\*|\?|[.+^${}()|[\]\\]/g, (m, not, set) => (m === "*" ? "[^/]*" : m === "?" ? "[^/]" : set !== undefined && m.length > 1 ? `[${not ? "^" : ""}${set.replace(/\\/g, "\\\\")}]` : `\\${m}`));
    return new RegExp(`^${src}$`, "u");
}

function matchSegs(pat, parts) {
    if (!pat.length) return !parts.length;
    if (pat[0] === "**") {
        if (pat.length === 1) return parts.length > 0;
        for (let i = 0; i <= parts.length; i++) if (matchSegs(pat.slice(1), parts.slice(i))) return true;
        return false;
    }
    return parts.length > 0 && segment(pat[0]).test(parts[0]) && matchSegs(pat.slice(1), parts.slice(1));
}

/* matches says whether pattern takes the file at rel, as files.Match does:
 * without a slash it is of a name at any depth, with one of the whole
 * path; one ending in a plain name takes all in a folder called so. */
export function matches(pattern, rel) {
    pattern = pattern.replace(/^\.\//, "").replace(/^\//, "");
    const whole = pattern.replace(/\/$/, "");
    let pat = whole.split("/");
    const parts = rel.split("/");
    if (pat.length === 1 && whole !== "**") pat = ["**", ...pat];
    if (whole === pattern && matchSegs(pat, parts)) return true;
    return !hasMeta(pat[pat.length - 1]) && matchSegs([...pat, "**", "*"], parts);
}

const DOCUMENT = /\.(docx?|pptx?|xlsx?|pdf|eml|msg|od[tsp]|rtf)$/i;
const MEDIA = /\.(png|jpe?g|gif|webp|bmp|tiff?|mp4|m4v|mov|mkv|webm|wav|aiff?|flac|mp3|og[ga]|opus|aac|m4a)$/i;
const SNIFF = 64 << 10;

/* kindOf is "" for a text, or why the file is not one. */
export async function kindOf(file, name) {
    if (!file.size) return "empty";
    if (DOCUMENT.test(name)) return "of pictures, sound, video or documents";
    const b = new Uint8Array(await file.slice(0, SNIFF).arrayBuffer());
    try {
        const t = new TextDecoder("utf-8", { fatal: true }).decode(b, { stream: file.size > SNIFF });
        if (!t.includes("\0")) return t.trim() ? "" : "empty";
    } catch {
        /* not UTF-8 */
    }
    return MEDIA.test(name) ? "of pictures, sound, video or documents" : "not text";
}

/* takeFolder are the items (their paths from the folder) that a flow's
 * patterns take, each with its file, and how many were left out, in words. */
export async function takeFolder(items, patterns = []) {
    const include = (patterns || []).filter((p) => !p.startsWith("!"));
    const exclude = (patterns || []).filter((p) => p.startsWith("!")).map((p) => p.slice(1));
    const left = new Map();
    const leave = (why) => left.set(why, (left.get(why) || 0) + 1);
    const wanted = items
        .filter((x) => !x.path.split("/").slice(0, -1).some(skippedDir))
        .filter((x) => {
            const ok = !exclude.some((p) => matches(p, x.path)) && (!include.length || include.some((p) => matches(p, x.path)));
            if (!ok) leave("the patterns do not take");
            return ok;
        })
        .sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
    const texts = [], media = [];
    const load = async (x) => {
        const file = await x.load();
        return { path: x.path, file, why: await kindOf(file, x.path) };
    };
    for (let i = 0; i < wanted.length; i += 16) {
        for (const x of await Promise.all(wanted.slice(i, i + 16).map(load))) {
            if (!x.why) texts.push(x);
            else if (x.why.startsWith("of ")) media.push(x);
            else leave(x.why);
        }
    }
    let files = texts;
    if (include.length) files = [...texts, ...media].sort((a, b) => (a.path < b.path ? -1 : 1));
    else if (!texts.length) files = media;
    else if (media.length) left.set(media[0].why, media.length);
    return { files, note: [...left].map(([why, n]) => `${n} ${why}`).join(", ") };
}

/* pickedItems are picked files as items: a picked folder's by their path
 * in it. */
export const pickedItems = (files) => files.map((f) => ({ path: (f.webkitRelativePath || f.name).split("/").slice(f.webkitRelativePath ? 1 : 0).join("/"), load: async () => f }));

/* dropped are the files and folders of a drop: {files, folders: [{name,
 * items}]}. The entries are taken before anything is awaited: the browser
 * forgets them after. */
export async function dropped(data) {
    const entries = [...(data?.items || [])].map((i) => i.webkitGetAsEntry?.()).filter(Boolean);
    if (!entries.some((e) => e.isDirectory)) return { files: [...(data?.files || [])], folders: [] };
    const fileOf = (e) => new Promise((ok, no) => e.file(ok, no));
    const walk = async (dir, at, out) => {
        const r = dir.createReader();
        for (;;) {
            const es = await new Promise((ok, no) => r.readEntries(ok, no));
            if (!es.length) return out;
            for (const e of es) {
                if (!e.isDirectory) out.push({ path: at + e.name, load: () => fileOf(e) });
                else if (!skippedDir(e.name)) await walk(e, `${at}${e.name}/`, out);
            }
        }
    };
    const files = [], folders = [];
    for (const e of entries) {
        if (e.isDirectory) folders.push({ name: e.name, items: await walk(e, "", []) });
        else files.push(await fileOf(e));
    }
    return { files, folders };
}

/* cleanPath is dir and rel as one path, without . and .. in it. */
export function cleanPath(dir, rel) {
    const out = [];
    for (const s of `${dir}/${rel}`.split("/")) {
        if (s === "..") out.pop();
        else if (s && s !== ".") out.push(s);
    }
    return out.join("/");
}

/* fromBase64 is the file a flow file holds, and toBase64 what holds one. */
export function fromBase64(data, name) {
    return new File([Uint8Array.from(atob(data), (c) => c.charCodeAt(0))], name.split("/").pop());
}

export async function toBase64(file) {
    const b = new Uint8Array(await file.arrayBuffer());
    let s = "";
    for (let i = 0; i < b.length; i += 0x8000) s += String.fromCharCode(...b.subarray(i, i + 0x8000));
    return btoa(s);
}

/* MAX_HELD is the most bytes of files a flow is downloaded with. */
const MAX_HELD = 16 << 20;

/* holder gives inputs with the files they name in them, as long as there
 * is room; left are the names of those there was none for. */
export function holder(getBlob) {
    let room = MAX_HELD;
    const left = [];
    const hold = async (inputs) => {
        const out = [];
        for (const { blob, ...i } of inputs || []) {
            const f = blob ? await getBlob(blob) : null;
            if (f && f.size <= room) {
                room -= f.size;
                out.push({ name: i.name || i.path, kind: i.kind, data: await toBase64(f) });
            } else {
                out.push(i);
                if (i.path) left.push(i.name || i.path);
            }
        }
        return out;
    };
    return { hold, left };
}

/* namedInputs are the inputs a flow or test set in the folder dir names,
 * found among items: by path, else by name when one file has it; a folder
 * gives the files in it. keep keeps a file and gives its hash. */
export async function namedInputs(items, dir, inputs, patterns, keep) {
    const out = [], missing = [];
    for (const i of inputs || []) {
        if (i.data) { // whole, in the flow file itself
            const { data, ...rest } = i;
            const name = i.name || "input";
            out.push({ ...rest, name, path: name, blob: await keep(fromBase64(data, name), name.split("/").pop()) });
            continue;
        }
        if (!i.path) {
            out.push({ ...i, name: i.name || "text" });
            continue;
        }
        const rel = i.path.replace(/\\/g, "/");
        const full = cleanPath(dir, rel);
        const base = full.split("/").pop();
        const called = items.filter((x) => x.path.split("/").pop() === base);
        const hit = items.find((x) => x.path === full);
        const one = hit || (called.length === 1 ? called[0] : null);
        if (one) {
            const shown = hit ? cleanPath("", rel) : base;
            out.push({ name: i.name || shown, path: shown, kind: i.kind, blob: await keep(await one.load(), base) });
            continue;
        }
        const under = items.filter((x) => !full || x.path.startsWith(`${full}/`)).map((x) => ({ path: full ? x.path.slice(full.length + 1) : x.path, load: x.load }));
        const { files } = await takeFolder(under, patterns);
        if (!files.length) missing.push(rel);
        for (const f of files) {
            const path = cleanPath(rel, f.path);
            out.push({ name: i.name ? `${i.name}/${f.path}` : path, path, kind: i.kind, blob: await keep(f.file, f.path.split("/").pop()) });
        }
    }
    return { inputs: out, missing };
}

/* namesOf are names in a line: all of a few, the first of many. */
export const namesOf = (names) => (names.length > 6 ? `${names.slice(0, 5).join(", ")} and ${names.length - 5} more` : names.join(", "));
