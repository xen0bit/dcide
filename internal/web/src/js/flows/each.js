/* A flow run over each of several files: which files a run reads, and the
 * finished runs grouped for the chart. As internal/flow/each.go and
 * internal/gui/eachchart.go do; nothing here touches the page. */

import { segmentBar } from "../answers.js";

export const ITEM = "item"; // what a node's Reads calls the file of a run over each

const same = (a, b) => a.toLowerCase() === b.toLowerCase();

/* readBy says whether a node reading names (none: everything) reads the
 * input i ({name, item}). */
export function readBy(i, names) {
    const name = i.name || i.path || "text";
    return !names?.length || names.some((n) => same(n, name) || same(n, name.split("/").pop()) || (i.item && same(n, ITEM)));
}

/* eachRecords is records as one run's inputs for each file: the file,
 * marked as the item, and the text, which goes with every one. */
export function eachRecords(records) {
    const file = (r) => r.blob || r.path;
    const shared = records.filter((r) => !file(r));
    return records.filter(file).map((r) => [{ ...r, item: true }, ...shared]);
}

/* namesFiles says whether an ask node names a file it reads: such a flow
 * reads its files together unless told otherwise, as does one that goes
 * over them itself, with an each node. */
export function namesFiles(flow) {
    return (flow?.nodes || []).some((n) => n.kind === "each" || n.kind === "ask" && (n.inputs || []).some((s) => !same(s, ITEM) && !same(s, "text")));
}

/* textClash is the first ask node that would read two of texts at once,
 * "" for none: the model reads one a question. */
export function textClash(flow, texts) {
    return (flow?.nodes || []).find((n) => n.kind === "ask" && texts.filter((t) => readBy(t, n.inputs)).length > 1)?.id || "";
}

/* lastProb is the probability behind the last branch that has one. */
function lastProb(run) {
    for (let i = run.steps.length - 1; i >= 0; i--) if (run.steps[i].prob != null) return Number(run.steps[i].prob);
    return null;
}

/* answerOf is a run's last answer to question name of node. */
export function answerOf(run, node, name) {
    for (let i = (run?.steps?.length || 0) - 1; i >= 0; i--) {
        const s = run.steps[i];
        if (s.node === node && s.answers?.[name]) return s.answers[name];
    }
    return null;
}

/* answerGroup is the group an answer is drawn in. */
function answerGroup(a) {
    switch (a.type) {
        case "noul":
            return Number(a.noul) >= 0.5 ? "yes" : "no";
        case "choice":
            return a.choices ? a.choices.join(", ") || "none" : a.choice || "don't know";
        case "score":
            return String(Math.round(Number(a.score)));
        case "box":
            return a.box ? "found" : "not found";
        case "boxes":
            return a.boxes?.length ? "found" : "not found";
    }
    return a[a.type] == null ? "not found" : "found";
}

/* groupRuns groups finished runs for the chart. items are {name, run,
 * error}; order are the groups' names in the order to show them; show is
 * null to group by ending, else {node, name}, a question. Each group is
 * {name, kind, bars: [{index, v, strong, label, title}]}, kind "" or
 * "failed", "stopped" or "none" (not asked), which come last. */
export function groupRuns(items, order = [], show = null) {
    const groups = new Map();
    const add = (name, kind, bar) => {
        const key = `${kind}:${name}`;
        if (!groups.has(key)) groups.set(key, { name, kind, bars: [] });
        groups.get(key).bars.push(bar);
    };
    items.forEach((it, index) => {
        const { run } = it;
        const err = it.error || (run && !run.stopped && run.error) || "";
        if (show) {
            const a = answerOf(run, show.node, show.name);
            if (!a) return add("not asked", "none", { index, v: 0.08, strong: false, label: "", title: `${it.name}: ${err || "not asked"}` });
            const levels = a.legend ? Object.keys(a.legend).length - 1 : 0;
            const b = segmentBar(a, a.type, { levels });
            const g = answerGroup(a);
            const label = a.type === "noul" || a.type === "choice" ? "" : b.label;
            return add(g, "", { index, v: b.v, strong: b.strong, label, title: `${it.name}: ${label || g} (${Math.round(100 * b.v)}%)` });
        }
        if (err) return add("failed", "failed", { index, v: 1, strong: false, label: "", title: `${it.name}: ${err}` });
        if (!run || run.stopped) return add("stopped", "stopped", { index, v: 1, strong: false, label: "", title: `${it.name}: stopped` });
        const p = lastProb(run);
        add(run.ending, "", { index, v: p ?? 1, strong: p != null, label: "", title: `${it.name}: ${run.ending}${p == null ? "" : `, ${Math.round(100 * p)}%`}` });
    });
    const kinds = ["", "none", "stopped", "failed"];
    const at = (g) => {
        const i = order.indexOf(g.name);
        return i < 0 ? order.length : i;
    };
    return [...groups.values()].sort((a, b) => kinds.indexOf(a.kind) - kinds.indexOf(b.kind) || at(a) - at(b) || a.name.localeCompare(b.name, undefined, { numeric: true }));
}
