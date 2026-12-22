/* What agents did, as the server's feed tells it (internal/activity): a
 * snapshot of the calls, then updates to them; and the words a call is
 * said in, which are the window's too (internal/activity/words.go). Calls
 * are not changed once shown: an update replaces the call it is about. */

import { normFlow } from "../flows/model.js";
import { parse, toPlain } from "../ojson.js";

/* callOf is a call as the page holds it: plain, but for its questions,
 * whose order matters, and its flows, as the Flows tab holds them. */
export function callOf(m) {
    const c = toPlain(m);
    c.questions = m.get("questions") || null;
    c.items = c.items || [];
    c.inputs = c.inputs || [];
    c.flows = (m.get("flows") || []).map((f) => {
        const out = toPlain(f);
        out.flow = f.get("flow") ? normFlow(f.get("flow")) : null;
        out.subflows = new Map([...(f.get("subflows") || new Map())].map(([k, v]) => [k, normFlow(v)]));
        out.issues = out.issues || [];
        return out;
    });
    return c;
}

/* readLine is a line of the stream. */
export function readLine(text) {
    const m = parse(text);
    const snap = m.get("snapshot"), up = m.get("update");
    if (snap) {
        const s = { feed: snap.get("feed"), dropped: snap.get("dropped") || 0, sessions: toPlain(snap.get("sessions") || []) };
        s.calls = (snap.get("calls") || []).map(callOf);
        return { snapshot: s };
    }
    if (up) {
        const start = up.get("start");
        const u = toPlain(up);
        if (start) u.start = callOf(start);
        return { update: u };
    }
    return {};
}

export const over = (x) => x.state !== "waiting" && x.state !== "running";

export class Feed {
    constructor() {
        this.feed = "";
        this.calls = []; // oldest first
        this.sessions = [];
        this.dropped = 0;
        this.kept = new Set(); // calls of a server that has stopped since
    }

    /* apply takes a line, and returns the call that began, if one did. */
    apply(line) {
        if (line.snapshot) return this.snapshot(line.snapshot);
        const u = line.update;
        if (!u) return null;
        if (u.session) {
            this.seen(u.session);
            return null;
        }
        if (u.start) {
            this.seen(u.start.session);
            this.calls = [...this.calls, u.start];
            return u.start;
        }
        const at = this.calls.findIndex((c) => c.id === u.call);
        if (at < 0) return null;
        if (u.gone) this.calls = this.calls.filter((_, i) => i !== at);
        else {
            this.calls = [...this.calls];
            this.calls[at] = changed(this.calls[at], u);
        }
        return null;
    }

    snapshot(s) {
        const old = this.calls;
        const have = new Set(s.calls.map((c) => c.id));
        if (this.feed && s.feed !== this.feed) {
            // The model was loaded again: its feed is new, and empty. What
            // was seen before stays, below it.
            const was = old.filter((c) => !have.has(c.id)).map((c) => (over(c) ? c : ended(c, { state: "cancelled", error: "the server stopped before this ended here" })));
            this.kept = new Set(was.map((c) => c.id));
            s = { ...s, calls: [...was, ...s.calls] };
        } else this.kept = new Set([...this.kept].filter((id) => have.has(id)));
        const known = new Set(old.map((c) => c.id));
        const first = !this.feed;
        Object.assign(this, { feed: s.feed, calls: s.calls, sessions: s.sessions, dropped: s.dropped });
        this.missed = first ? 0 : s.calls.filter((c) => !known.has(c.id)).length;
        return null;
    }

    seen(s) {
        const at = this.sessions.findIndex((x) => x.id === s.id);
        this.sessions = at < 0 ? [...this.sessions, s] : this.sessions.map((x, i) => (i === at ? s : x));
    }

    call(id) {
        return this.calls.find((c) => c.id === id) || null;
    }

    connected() {
        return this.sessions.filter((s) => s.connected);
    }

    /* flows is every flow agents checked, ran or tested, the last used
     * first, each in its latest version, with the last call that ran it
     * and the last that tested it. */
    flows() {
        const out = new Map();
        for (const call of [...this.calls].reverse()) {
            call.flows.forEach((doc, i) => {
                const key = flowKey(call, i);
                if (!out.has(key)) out.set(key, { key, call, index: i, doc, ran: null, tested: null });
                const u = out.get(key);
                if (call.tool === "flow_test" && !u.tested) u.tested = { call, index: i };
                const item = call.items.find((it) => (it.flow || 0) === i && it.state !== "waiting");
                if (item && !u.ran) u.ran = { call, item };
            });
        }
        return [...out.values()];
    }
}

export function flowKey(call, i) {
    const f = call.flows[i];
    return f.key || f.path || `${call.session.id}\0${f.name}`;
}

function ended(c, e) {
    const left = e.state === "failed" ? "failed" : "cancelled";
    return { ...c, state: e.state, error: e.error, seconds: e.seconds, stage: "", items: c.items.map((it) => (over(it) ? it : { ...it, state: left })) };
}

function changed(c, u) {
    const n = { ...c };
    if (u.model) n.model = u.model;
    if (u.stage !== undefined) n.stage = u.stage;
    else if (u.item && c.items[u.item.i]) {
        const old = c.items[u.item.i];
        n.items = [...c.items];
        n.items[u.item.i] = { ...u.item, name: u.item.name || old.name, expect: u.item.expect || old.expect, steps: u.item.steps || old.steps, inputs: u.item.inputs || old.inputs, flow: u.item.flow || old.flow };
    } else if (u.step && c.items[u.step.i]) {
        const old = c.items[u.step.i];
        n.items = [...c.items];
        n.items[u.step.i] = { ...old, state: "running", steps: [...(old.steps || []), u.step.step] };
    } else if (u.end) return ended(n, u.end);
    return n;
}

/* Words. */

export const plural = (n, one) => (n === 1 ? `1 ${one}` : `${n} ${one}s`);

/* outcome is how a call stands to who watches: its state, but failed when
 * it ended with a flow that would not run, a test that did not pass, or
 * all of its work failed. */
export function outcome(c) {
    if (c.state !== "done") return c.state;
    if (c.tool === "flow_check") return c.flows.every(runs) ? "done" : "failed";
    if (c.tool === "flow_test") return c.items.every((it) => it.pass) ? "done" : "failed";
    if (!c.items.length) return "done";
    return c.items.every((it) => it.state === "failed") ? "failed" : "done";
}

export function title(c) {
    const done = over(c);
    const about = (ins = []) => {
        if (ins.length !== 1) return plural(ins.length, "input");
        const name = c.inputs[ins[0]]?.name;
        return name && name !== "text" ? name : "a text";
    };
    const flows = c.flows.length === 0 ? "a flow" : c.flows.length === 1 ? c.flows[0].name : plural(c.flows.length, "flow");
    switch (c.tool) {
        case "ask":
        case "ask_each": {
            const verb = done ? "Asked" : "Asking";
            if (!c.items.length) return verb;
            const files = c.items.every((it) => it.inputs?.length && c.inputs[it.inputs[0]].held);
            const of = c.tool === "ask" ? about(c.items[0].inputs) : plural(c.items.length, files ? "file" : "input");
            return `${verb} ${plural(c.questions instanceof Map ? c.questions.size : 0, "question")} of ${of}`;
        }
        case "flow_run":
            return c.items.length ? `${done ? "Ran" : "Running"} ${flows} on ${about(c.items[0].inputs)}` : `Tried to run ${flows}`;
        case "flow_test":
            return `${done ? "Tested" : "Testing"} ${flows}`;
        case "flow_check":
            return `Checked ${flows}`;
    }
    return c.tool;
}

export const runs = (f) => !!f.flow && !f.issues.some((i) => !i.warning);

export function tail(c) {
    if (c.state === "failed") return `failed: ${c.error || ""}`;
    if (c.state === "cancelled") return "cancelled";
    const bits = [];
    const n = c.items.length;
    const failed = c.items.filter((it) => it.state === "failed").length;
    const it = c.items[0];
    if (c.tool === "ask" && it?.error) bits.push(`failed: ${it.error}`);
    if (c.tool === "ask_each") {
        bits.push(over(c) ? "done" : `${c.items.filter(over).length} done`);
        if (failed) bits.push(`${failed} failed`);
    }
    if (c.tool === "flow_run" && n === 1) {
        const next = it.steps?.at(-1)?.next;
        if (it.error) bits.push(`failed: ${it.error}`);
        else if (it.ending) bits.push(it.ending);
        else if (next) bits.push(`at ${next}`);
    }
    if (c.tool === "flow_test") bits.push(over(c) ? `${c.items.filter((x) => x.pass).length} of ${n} passed` : `${c.items.filter(over).length} of ${n} run`);
    if (c.tool === "flow_check") {
        const bad = c.flows.filter((f) => !runs(f)).length;
        bits.push(!bad ? "runs" : c.flows.length === 1 ? "would not run" : `${bad} would not run`);
    }
    if (c.stage) bits.push(c.stage);
    return bits.join(" · ");
}

export function sentence(c) {
    const t = tail(c);
    return t ? `${title(c)} · ${t}` : title(c);
}

/* resultOf is an item's answers as an answer panel draws them, in the
 * order they were asked. */
export function resultOf(c, it, lineOf) {
    const have = it.answers || {};
    const names = c.questions instanceof Map ? [...c.questions.keys()].filter((n) => n in have) : [];
    for (const n of Object.keys(have)) if (!names.includes(n)) names.push(n);
    return { names, answers: have, input_tokens: it.tokens || 0, seconds: it.seconds || 0, device: it.device || c.model || "", fallback: it.fallback, segments: it.segments, lines: names.map((n) => lineOf(have[n])) };
}

/* filters are the ways to narrow an ask_each's rows: by failure, and by
 * the answers to its yes-or-no and choice questions. */
export function filters(c) {
    const out = [["", "every answer"], ["failed", "failed"]];
    if (!(c.questions instanceof Map)) return out;
    for (const [name, q] of c.questions) {
        const type = q instanceof Map ? q.get("type") : "";
        let values = [];
        if (type === "noul") values = ["yes", "no"];
        if (type === "choice") {
            const cr = q.get("criteria");
            values = cr instanceof Map ? [...cr.keys()] : Array.isArray(cr) ? cr.map(String) : [];
        }
        for (const v of values) out.push([JSON.stringify([name, v]), `${name}: ${v}`]);
    }
    return out;
}

export function matches(it, filter, threshold = 0.5) {
    if (!filter) return true;
    if (filter === "failed") return it.state === "failed";
    const [name, v] = JSON.parse(filter);
    const a = it.answers?.[name];
    if (!a) return false;
    if (a.type === "noul") return (Number(a.noul) >= threshold ? "yes" : "no") === v;
    return Array.isArray(a.choices) ? a.choices.includes(v) : a.choice === v;
}
