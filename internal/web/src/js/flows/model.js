/* A flow as the page holds it: a plain object, as NAME.flow.json writes it,
 * with each ask node's questions a Map so their order survives (see
 * ojson.js). Inputs the page keeps carry the hash their file is kept under
 * ("blob"), which the file written out leaves out. */

import { call } from "../api.js";
import { fromPlain, parse, stringify, toPlain } from "../ojson.js";

function get(v, k) {
    return v instanceof Map ? v.get(k) : v?.[k];
}

function plainOf(v) {
    return v instanceof Map || Array.isArray(v) ? toPlain(v) : v;
}

/* some is an object with something in it, or undefined. */
const some = (o) => (o && Object.keys(o).length ? o : undefined);

export function normInput(i) {
    i = plainOf(i) || {};
    const out = {};
    for (const k of ["name", "path", "text", "data", "kind", "blob"]) if (i[k] !== undefined && i[k] !== "") out[k] = i[k];
    return out;
}

export function normNode(n) {
    const q = get(n, "questions");
    const node = {
        id: get(n, "id") || "",
        kind: get(n, "kind") || "",
        title: get(n, "title") || undefined,
        x: Number(get(n, "x")) || 0,
        y: Number(get(n, "y")) || 0,
        questions: q === undefined || q === null ? undefined : q instanceof Map ? q : fromPlain(q),
        inputs: plainOf(get(n, "inputs")) || undefined,
        branches: (plainOf(get(n, "branches")) || []).map((b) => ({ when: (b.when || []).map((c) => ({ ...c })), to: b.to || "" })),
        next: get(n, "next") || undefined,
        set: plainOf(get(n, "set")) || undefined,
        add: plainOf(get(n, "add")) || undefined,
        let: some(plainOf(get(n, "let"))),
        flow: get(n, "flow") || undefined,
        with: some(plainOf(get(n, "with"))),
        over: get(n, "over") || undefined,
        as: get(n, "as") || undefined,
        collect: get(n, "collect") || undefined,
        on_error: get(n, "on_error") || undefined,
        jq: plainOf(get(n, "jq")) || undefined,
        into: get(n, "into") || undefined,
        ending: get(n, "ending") || undefined,
    };
    if (!node.branches.length) node.branches = undefined;
    return node;
}

const list = (a) => (a?.length ? a : undefined);

/* normSubflows are the flows a flow holds, by the name its nodes give. */
function normSubflows(v) {
    const all = v instanceof Map ? [...v] : Object.entries(v || {});
    return some(Object.fromEntries(all.filter(([, f]) => f).map(([k, f]) => [k, normFlow(f)])));
}

/* normFlow is a parsed flow (Maps, or a plain object) as the page holds it:
 * its tests, when it has them in it, are for testsOf to read. */
export function normFlow(v) {
    return {
        name: get(v, "name") || "",
        summary: get(v, "summary") || undefined,
        start: get(v, "start") || "",
        max_steps: Number(get(v, "max_steps")) || undefined,
        params: list(plainOf(get(v, "params"))),
        result: get(v, "result") || undefined,
        outputs: some(plainOf(get(v, "outputs"))),
        files: list(plainOf(get(v, "files"))),
        nodes: (get(v, "nodes") || []).map(normNode),
        inputs: (get(v, "inputs") || []).map(normInput),
        subflows: normSubflows(get(v, "subflows")),
    };
}

export function parseFlow(text) {
    return normFlow(parse(text));
}

/* testsOf are the test cases a flow file holds. */
export function testsOf(text) {
    return toPlain(parse(text).get("tests") || []);
}

/* forServer is the flow as the server reads it: no kept hashes. */
export function forServer(f, { keepBlobs = false } = {}) {
    const nodes = f.nodes.map((n) => ({
        id: n.id,
        kind: n.kind,
        title: n.title || undefined,
        x: n.x || undefined,
        y: n.y || undefined,
        questions: n.questions,
        inputs: n.inputs?.length ? n.inputs : undefined,
        branches: n.branches?.length ? n.branches : undefined,
        next: n.next || undefined,
        set: n.set && Object.keys(n.set).length ? n.set : undefined,
        add: n.add && Object.keys(n.add).length ? n.add : undefined,
        let: some(n.let),
        flow: n.flow || undefined,
        with: some(n.with),
        over: n.over || undefined,
        as: n.as || undefined,
        collect: n.collect || undefined,
        on_error: n.on_error || undefined,
        jq: n.jq?.length ? n.jq : undefined,
        into: n.into || undefined,
        ending: n.ending || undefined,
    }));
    const inputs = (f.inputs || []).map((i) => {
        const o = { name: i.name, path: i.path, text: i.text, data: i.data, kind: i.kind };
        if (keepBlobs) o.blob = i.blob;
        return o;
    });
    const subflows = some(Object.fromEntries(Object.entries(f.subflows || {}).map(([k, s]) => [k, forServer(s, { keepBlobs })])));
    return { name: f.name, summary: f.summary, start: f.start, max_steps: f.max_steps, params: list(f.params), result: f.result || undefined, outputs: some(f.outputs), files: list(f.files), nodes, inputs: inputs.length ? inputs : undefined, subflows };
}

/* fileText is NAME.flow.json, as dcide flow run reads it. */
export function fileText(f) {
    return stringify(forServer(f), 2) + "\n";
}

export function clone(f) {
    return parseFlow(stringify(forServer(f, { keepBlobs: true })));
}

/* callFlow posts to path and reads the flow it answers, order kept. */
export async function callFlow(path, body, key = "flow") {
    const text = await call(path, { body, raw: true }).then((r) => r.text());
    const v = parse(text);
    if (!key) return normFlow(v);
    const out = toPlain(v);
    out[key] = normFlow(v.get(key));
    return out;
}

/* condLabel is a condition as words, as flow.Cond.String writes it. */
export function condLabel(c) {
    if (c.expr) return c.not ? `not (${c.expr})` : c.expr;
    const parts = [];
    if (c.is) parts.push(`is ${c.is}`);
    if (c.above != null) parts.push(`above ${c.above}`);
    if (c.below != null) parts.push(`below ${c.below}`);
    if (c.found != null) parts.push(c.found ? "found" : "not found");
    if (c.answered != null) parts.push(c.answered ? "answered" : "not answered");
    let s = c.ref + (parts.length ? ` ${parts.join(", ")}` : "");
    if (c.not) s = `not (${s})`;
    return s;
}

export function branchLabel(b) {
    return b.when?.length ? b.when.map(condLabel).join(" and ") : "always";
}

export const takesBranches = (kind) => kind === "ask" || kind === "rule" || runsFlow(kind);

/* runsFlow says whether a kind of node runs another flow. */
export const runsFlow = (kind) => kind === "flow" || kind === "each";

/* ports are a node's ways out: its branches, then next ("otherwise"
 * after branches). An end node has none. */
export function ports(n) {
    if (n.kind === "end") return [];
    const out = [];
    if (takesBranches(n.kind)) (n.branches || []).forEach((b, i) => out.push({ index: i, label: branchLabel(b), to: b.to }));
    out.push({ index: -1, label: out.length ? "otherwise" : "next", to: n.next || "" });
    return out;
}

export function setTarget(n, i, to) {
    if (i === -1 || !n.branches || i >= n.branches.length) n.next = to || undefined;
    else n.branches[i].to = to;
}

/* questionTypes are an ask node's questions as conditions see them. */
export function questionTypes(n) {
    if (!(n.questions instanceof Map)) return [];
    return [...n.questions].map(([name, q]) => {
        const type = q instanceof Map ? q.get("type") : "";
        const c = q instanceof Map ? q.get("criteria") : null;
        let values = [];
        if (type === "noul") values = ["yes", "no"];
        else if (type === "choice" && c instanceof Map) values = [...c.keys()];
        else if (type === "score" && Array.isArray(c)) values = c.map(String);
        return { name, type: type === "number" && Array.isArray(q.get("range")) ? "estimate" : type, text: q instanceof Map ? q.get("instructions") || "" : "", values, multiple: q instanceof Map && q.get("multiple") === true };
    });
}

/* refs are what a node's conditions can test: its own questions, earlier
 * ask nodes' (node.name), sub-flow endings, and the variables set nodes
 * set (vars.name); whether a node was passed; and an expression. */
export function refs(f, n) {
    const out = [];
    const add = (ref, type, values, label) => out.push({ ref, type, values: values || [], label: label || ref });
    if (n.kind === "ask") for (const q of questionTypes(n)) add(q.name, q.type, q.values, `${q.name} (${q.type})`);
    if (n.kind === "flow") add("ending", "ending", [], "ending (of the sub-flow)");
    if (n.kind === "each") for (const [k, l] of EACH) add(k, "count", [], `${k} (${l})`);
    for (const m of f.nodes) {
        if (m.id === n.id) continue;
        if (m.kind === "ask") for (const q of questionTypes(m)) add(`${m.id}.${q.name}`, q.type, q.values, `${m.id}.${q.name} (${q.type})`);
        if (m.kind === "flow") add(`${m.id}.ending`, "ending", [], `${m.id}.ending`);
        if (m.kind === "each") for (const [k] of EACH) add(`${m.id}.${k}`, "count", [], `${m.id}.${k}`);
    }
    for (const v of varNames(f)) add(`vars.${v}`, "var", [], `vars.${v}`);
    if (!out.length) return out;
    for (const m of f.nodes) if (m.id !== n.id && m.kind !== "start" && m.kind !== "end") add(m.id, "ran", [], `${m.id} (the node)`);
    add("", "expr", [], "an expression…");
    return out;
}

/* EACH is what conditions can test of an each node. */
const EACH = [["count", "how many it ran over"], ["failed", "how many runs failed"], ["collected", "how many results"]];

/* varNames are the variables a flow can have. */
export function varNames(f) {
    const vars = new Set(f.params || []);
    for (const m of f.nodes) {
        for (const k of [...Object.keys(m.set || {}), ...Object.keys(m.add || {}), ...Object.keys(m.let || {})]) vars.add(k);
        if (m.collect) vars.add(m.collect);
        if (m.into) vars.add(m.into);
    }
    return [...vars];
}

export const EXT = ".flow.json";
export const TESTS_EXT = ".tests.json";

/* itemName is what an each node ran over, in a few words, as
 * flow.Run.ItemName says it. */
export function itemName(run) {
    const m = run.item;
    if (!m || typeof m !== "object") return String(m ?? "");
    const name = m.file || m.name || m.title || m.id;
    if (!name) return JSON.stringify(m).slice(0, 60);
    const l = [m.window, m.lines].find((x) => Array.isArray(x) && x.length === 2);
    if (!l) return String(name);
    const c = Array.isArray(m.chars) && m.chars.length === 2 ? ` (characters ${m.chars[0]}-${m.chars[1]})` : "";
    return `${name}:${l[0]}-${l[1]}${c}`;
}
