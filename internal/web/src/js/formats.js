/* File formats, without the page: a batch's results as `dcide --each`
 * writes them, and saved asks (.dcide) as the window reads them. */

export const SAVED_VERSION = 1;
export const SAVED_EXT = ".dcide";

/* checkSaved refuses what dcide cannot open, as session.Saved.Check does;
 * s is parsed with ojson (objects as Maps). */
export function checkSaved(s) {
    if (!(s instanceof Map)) throw new Error("not a saved ask: not a JSON object");
    const v = s.get("dcide");
    if (typeof v !== "number" || v < 1) throw new Error(`not a saved ask: no "dcide" version`);
    if (v > SAVED_VERSION) throw new Error(`saved by a later dcide (format ${v}): update dcide to open it`);
    const kind = s.get("kind");
    if (kind !== "ask" && kind !== "batch") throw new Error(`a saved file is an ask or a batch, not "${kind}"`);
    if (!(s.get("questions") instanceof Map) || !s.get("questions").size) throw new Error("the saved file has no questions");
    if (kind === "batch" && !(s.get("batch") instanceof Map)) throw new Error(`a saved batch has a "batch" member`);
    return s;
}

/* Rows of a batch are the server's: {shown, line, error, scalars, marked,
 * record}. */

/* tsvEscape is a field of a TSV line, as session.TSVEscape writes it. */
export function tsvEscape(s) {
    return String(s).replace(/\\/g, "\\\\").replace(/\t/g, "\\t").replace(/\n/g, "\\n").replace(/\r/g, "\\r");
}

export function exportRows(rows, format) {
    let out = "";
    for (const r of rows) {
        switch (format) {
            case "jsonl":
                out += JSON.stringify(r.record) + "\n";
                break;
            case "tsv":
                if (r.error) continue;
                out += [tsvEscape(r.shown), ...(r.scalars || []).map(tsvEscape)].join("\t") + "\n";
                break;
            case "matches":
                if (r.marked) out += r.shown + "\n";
                break;
            default:
                throw new Error(`no format ${format}`);
        }
    }
    return out;
}

/* globMatch reports whether a file's name matches any of the patterns:
 * comma- or space-separated, * and ? as wildcards, case ignored. An empty
 * list matches everything. */
export function globMatch(name, patterns) {
    const ps = String(patterns || "")
        .split(/[,\s]+/)
        .map((p) => p.trim())
        .filter(Boolean);
    if (!ps.length) return true;
    return ps.some((p) => new RegExp(`^${p.replace(/[.+^${}()|[\]\\]/g, "\\$&").replace(/\*/g, ".*").replace(/\?/g, ".")}$`, "i").test(name));
}

/* folderFiles are the files of a picked folder matching the patterns, its
 * subfolders' too when recurse. */
export function folderFiles(files, patterns, recurse) {
    return files.filter((f) => {
        const rel = f.webkitRelativePath || f.name;
        const depth = rel.split("/").length - 1;
        if (!recurse && depth > 1) return false;
        return globMatch(f.name, patterns);
    });
}

/* clock is seconds as m:ss, or h:mm:ss, as progress.Clock writes it. */
export function clock(sec) {
    const t = Math.round(Math.max(Number(sec) || 0, 0));
    const pad = (n) => String(n).padStart(2, "0");
    if (t >= 3600) return `${Math.floor(t / 3600)}:${pad(Math.floor(t / 60) % 60)}:${pad(t % 60)}`;
    return `${Math.floor(t / 60)}:${pad(t % 60)}`;
}

/* progressText is a progress snapshot (progress.Snapshot) in one line, as
 * Snapshot.Line writes it: "segment 3/12 (24–36 s) · thinking · 0:41 ·
 * ~1:20 left". */
export function progressText(p) {
    const parts = [];
    for (const l of p.levels || []) {
        if (!l.unit) continue;
        let n = (l.done || 0) + 1;
        if (l.total > 0 && n > l.total) n = l.total;
        let s = `${l.unit} ${n}`;
        if (l.total > 0) s += `/${l.total}`;
        if (l.label) s += ` (${l.label})`;
        parts.push(s);
    }
    if (p.stage) parts.push(p.stage);
    parts.push(clock(p.elapsed));
    if (p.eta >= 0) parts.push(`~${clock(p.eta)} left${p.scope ? ` in this ${p.scope}` : ""}`);
    return parts.join(" · ");
}

/* ofFiles is snapshot p of the work on one of several files, as progress
 * of them all: file is {done, total, label}, elapsed the seconds since the
 * first began. */
export function ofFiles(p, file, elapsed) {
    const fraction = (file.done + Math.min(Math.max(p.fraction, 0), 1)) / file.total;
    return { stage: p.stage, levels: [{ unit: "file", ...file }, ...(p.levels || [])], elapsed, fraction, eta: file.done ? elapsed / fraction - elapsed : -1 };
}
