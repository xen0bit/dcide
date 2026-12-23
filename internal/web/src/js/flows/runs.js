/* The panes under a flow: Result (a run's steps, each step's answers, and
 * forking from one), Tests (the flow's test set) and History (past runs,
 * kept in this browser). */

import { call, stream, withMedia } from "../api.js";
import { Results } from "../answers.js";
import { app, error, info, status, warn } from "../app.js";
import { button, copy, download, field, fill, h, modal, pickFiles, prompt, when } from "../dom.js";
import { answerDialog } from "../human.js";
import { namedInputs, namesOf, pickedItems } from "../files.js";
import { fromPlain, parse, stringify, toPlain } from "../ojson.js";
import * as store from "../store.js";
import { readBy } from "./each.js";
import { normFlow } from "./model.js";

/* stepThen and answersLine say what a step did, as session.StepThen and
 * session.AnswersLine do. */
export function answersLine(s) {
    if (s.kind === "end") return s.ending || "";
    const parts = [];
    for (const [k, v] of Object.entries(s.answers || {})) parts.push(`${k}=${scalarOf(v)}`);
    for (const k of Object.keys(s.set || {}).sort()) parts.push(`${k}=${fmtVal(s.set[k])}`);
    return parts.join(" ");
}

function fmtVal(v) {
    if (Array.isArray(v)) return `[${v.length} ${v.length === 1 ? "item" : "items"}]`;
    if (v && typeof v === "object") {
        const t = JSON.stringify(v);
        return t.length > 120 ? `${t.slice(0, 119)}…` : t;
    }
    return typeof v === "number" ? String(Number(v.toPrecision(4))) : typeof v === "string" ? v : JSON.stringify(v);
}

function scalarOf(v) {
    if (!v || typeof v !== "object") return fmtVal(v);
    switch (v.type) {
        case "noul":
            return `${Number(v.noul) >= 0.5 ? "yes" : "no"} (${Math.round(100 * Number(v.noul))}%)`;
        case "choice":
            return v.choices ? `[${v.choices.join(",")}]` : v.choice ?? "";
        case "score":
            return fmtVal(v.score);
        case "number":
        case "text":
        case "date":
            return v[v.type] == null ? "not found" : fmtVal(v[v.type]);
        case "box":
            return v.box ? "found" : "not found";
        case "boxes":
            return `${(v.boxes || []).length} found`;
    }
    return fmtVal(v);
}

export function stepThen(s) {
    if (s.kind === "end") return `ended ${s.ending}`;
    if (s.error) return `stopped: ${s.error}`;
    if (!s.next) return "";
    let t = s.took && s.took !== "next" && s.took !== "otherwise" ? `${s.took} → ${s.next}` : `→ ${s.next}`;
    if (s.prob != null) t += ` (${Math.round(100 * s.prob)}%)`;
    if (s.replayed) t += " · replayed";
    if (s.edited) t += " · edited";
    return t;
}

function stepWords(s) {
    switch (s.kind) {
        case "start":
            return "The run began here.";
        case "end":
            return `The run ended here: ${s.ending}.`;
        case "set":
        case "jq":
            return `Set ${answersLine(s)}.`;
        case "flow":
            return `Ran a sub-flow, which ended ${answersLine(s) || s.answers?.ending || ""}; its steps are listed under this one.`;
        case "each": {
            const failed = (s.runs || []).filter((r) => r.error).length;
            return `Ran a flow over ${(s.runs || []).length} items${failed ? `, ${failed} of which failed` : ""}; each is listed under this one.`;
        }
    }
    if (s.took === "otherwise" || s.took === "next") return `No branch held: went on to ${s.next}.`;
    return `Went on to ${s.next}: ${s.took}.`;
}

/* missedWords say why each branch before the one taken was not. */
function missedWords(s) {
    return (s.missed || []).map((m) => `Not ${m.to}: ${m.when} (${m.got}).`).join("\n");
}

/* itemName is what an each node ran over, in a few words, as
 * flow.Run.ItemName says it. */
export function itemName(run) {
    const m = run.item;
    if (!m || typeof m !== "object") return String(m ?? "");
    const name = m.file || m.name || m.title || m.id;
    if (!name) return JSON.stringify(m).slice(0, 60);
    const l = [m.window, m.lines].find((x) => Array.isArray(x) && x.length === 2);
    return l ? `${name}:${l[0]}-${l[1]}` : String(name);
}

export function outcome(run) {
    if (run.stopped) return "stopped";
    if (run.error) return "error";
    return run.ending || "";
}

/* ended is the outcome, marked when the run ended with a warning. */
export const ended = (run) => outcome(run) + (!run.stopped && !run.error && run.warnings?.length ? " ⚠" : "");

function tokens(run) {
    let n = 0;
    for (const s of run.steps || []) n += (s.tokens || 0) + (s.sub ? tokens(s.sub) : 0) + (s.runs || []).reduce((a, r) => a + tokens(r), 0);
    return n;
}

function inputNames(ins) {
    return namesOf((ins || []).map((i) => i.name || i.path || "text"));
}

/* RunPane is the Result tab; with watch, a run of somebody else's, which
 * is only looked at. */
export class RunPane {
    constructor(view, { watch = false } = {}) {
        this.v = view;
        this.idle = watch ? "Each step it takes shows here, with its answers." : "Run the flow (▶ Run, Ctrl+Enter): each step it takes shows here, with its answers.";
        this.head = h("div.note", this.idle);
        this.warns = h("div.warn", { hidden: true });
        this.outs = h("div.row.wrap");
        this.list = h("table.rows.steps");
        this.btns = watch ? [] : [
            button("Fork here", () => this.fork(false), { title: "run again from the selected step: the steps before it as they were, the model asked again from it on" }),
            button("Edit answers…", () => this.fork(true), { title: "change the selected step's answers, and run on from them: what if the model had said no?" }),
            button("Save as test…", () => this.saveAsTest(), { title: "keep these inputs, with the ending they reached, in the flow's test set" }),
            button("Copy JSON", () => this.copyJSON(), { title: "the whole run as JSON, as dcide flow run --json prints it" }),
        ];
        this.ans = new Results({ empty: "Select a step to see its answers." });
        this.el = h("div.runpane", this.head, this.warns, this.outs, h("div.split", h("div.steps", h("div.tablewrap", this.list), h("div.row", this.btns)), this.ans.el));
        this.clear();
    }

    clear() {
        this.run = null;
        this.steps = [];
        this.sel = -1;
        fill(this.list, h("tbody"));
        fill(this.outs);
        this.warns.hidden = true;
        this.ans.clear("Select a step to see its answers.");
        this.head.textContent = this.idle;
        this.head.className = "note";
        this.enable(false);
    }

    enable(on) {
        for (const b of this.btns) b.disabled = !on;
    }

    start(inputs) {
        this.clear();
        this.head.textContent = `Running over ${inputNames(inputs)}…`;
    }

    addStep(s) {
        this.steps.push(s);
        const i = this.steps.length - 1;
        const tb = this.list.querySelector("tbody");
        const tr = h("tr", { onclick: () => this.showStep(i) }, h("td.num", String(i + 1)), h("td", s.node), h("td", answersLine(s)), h("td", stepThen(s)));
        tb.append(tr);
        if (s.sub) for (const ss of s.sub.steps || []) tb.append(h("tr.dim", { onclick: () => this.showStep(i, ss) }, h("td"), h("td", `↳ ${ss.node}`), h("td", answersLine(ss)), h("td", stepThen(ss))));
        (s.runs || []).forEach((r, j) => {
            const asked = (r.steps || []).findLast((x) => x.kind === "ask");
            tb.append(h("tr.dim", { onclick: () => this.showStep(i, asked || { node: itemName(r), kind: "", missed: [], next: "", words: r.error ? `Failed: ${r.error}` : `Ended ${outcome(r)}.` }) },
                h("td"), h("td", `↳ ${j + 1}. ${itemName(r)}`), h("td", asked ? answersLine(asked) : ""), h("td", r.error ? `failed: ${r.error}` : `ended ${outcome(r)}`)));
        });
        tr.scrollIntoView({ block: "nearest" });
    }

    show(run) {
        this.clear();
        this.run = run;
        for (const s of run.steps || []) this.addStep(s);
        let text = `Ended ${run.ending} after ${run.steps.length} steps · ${inputNames(run.inputs)} · ${run.model || ""} · ${Number(run.seconds || 0).toFixed(1)} s · ${tokens(run)} tokens · run ${run.id}`;
        let cls = "note ok";
        if (run.stopped) [text, cls] = [`Stopped after ${run.steps.length} steps.`, "note"];
        else if (run.error) [text, cls] = [`Did not end: ${run.error}`, "note error"];
        if (run.parent) text += ` · forked from ${run.parent} at step ${run.fork_step}`;
        this.head.textContent = text;
        this.head.className = cls;
        const warned = (!run.error && run.warnings) || [];
        fill(this.warns, warned.map((w) => h("div", `⚠ ${w}`)));
        this.warns.hidden = !warned.length;
        const outs = Object.entries(run.outputs || {});
        if (outs.length) fill(this.outs, h("span.muted", "It made"), outs.map(([name, body]) => button(`⭳ ${name}`, () => download(name.split("/").pop(), body, "text/plain"), { class: "small", title: `download ${name}` })));
        this.enable(true);
        let sel = run.steps.length - 1;
        for (let i = run.steps.length - 1; i >= 0; i--) if (run.steps[i].kind === "ask") {
            sel = i;
            break;
        }
        if (sel >= 0) this.showStep(sel);
    }

    failed(msg) {
        this.head.textContent = msg;
        this.head.className = "note error";
    }

    async showStep(i, sub = null) {
        this.sel = i;
        [...this.list.querySelectorAll("tr")].forEach((tr) => tr.classList.remove("on"));
        const rows = [...this.list.querySelectorAll("tbody tr:not(.dim)")];
        rows[i]?.classList.add("on");
        const s = sub || this.steps[i];
        if (!s) return;
        if (this.run) this.v.light(this.run, i + 1);
        if (s.kind !== "ask") {
            this.ans.clear();
            this.ans.message([`${s.node}: ${s.words || stepWords(s)}`, missedWords(s)].filter(Boolean).join("\n"));
            return;
        }
        const f = sub ? null : this.run?.flow ? normFlow(this.run.flow) : this.v.flow;
        const node = f?.nodes.find((n) => n.id === s.node);
        const names = Object.keys(s.answers || {});
        const res = { names, answers: s.answers || {}, input_tokens: s.tokens || 0, seconds: s.seconds || 0, device: `step ${i + 1}`, lines: names.map((n) => scalarOf(s.answers[n])) };
        let picture = null;
        const ins = (this.run?.inputs || this.v.lastInputs || []).filter((x) => readBy(x, node?.inputs));
        const pics = ins.filter((x) => (x.blob || x.at !== undefined) && /\.(png|jpe?g|gif|webp|bmp|tiff?)$/i.test(x.name || x.path || ""));
        if (pics.length === 1) {
            const b = await this.v.blobOf(pics[0]);
            if (b) picture = this.v.resultPicture.show(b);
            if (this.sel !== i) return;
        }
        this.ans.show(res, s.questions ? fromPlain(s.questions) : node?.questions, { title: s.node, picture });
    }

    async fork(edit) {
        const run = this.run;
        const i = this.sel;
        if (!run || i < 0) return status("Select a step first");
        let answers;
        if (edit) {
            const s = run.steps[i];
            if (s.kind !== "ask") return status(`Step ${i + 1} is a ${s.kind} node: only an Ask node's answers can be edited`);
            const node = normFlow(run.flow).nodes.find((n) => n.id === s.node);
            if (!(node?.questions instanceof Map)) return warn(`step ${i + 1}: the node's questions are not in the run`);
            answers = await answerDialog(`Edit the answers of step ${i + 1} (${s.node})`, "Change the answers, then the run goes on from them, asking the model again from the next node.", node.questions, { current: s.answers || {} });
            if (!answers) return;
        }
        try {
            const r = await call("flows/fork", { body: { run: toWire(run), step: i + 1, answers } });
            await this.v.runScript(r.script, run.inputs, run.id, run.given);
        } catch (e) {
            warn(e.message);
        }
    }

    copyJSON() {
        if (!this.run) return;
        copy(JSON.stringify(toWire(this.run), null, 2)).then((ok) => ok && status("Copied the run as JSON"));
    }

    async saveAsTest() {
        const run = this.run;
        if (!run || run.error) return status("Run the flow to the end first: a test keeps the ending it reached");
        const first = run.inputs?.[0];
        let name = (first?.name || first?.path || "case").replace(/\.[^.]+$/, "");
        const endings = this.v.check?.endings || [];
        const got = await modal("Save as test", (close) => {
            const nameE = h("input", { type: "text", value: name });
            const exp = h("input", { type: "text", value: run.ending, list: "test-endings" });
            return [
                h("p.muted", "The test runs these inputs through the flow and passes when the run ends as expected."),
                field("Name", nameE),
                field("Should end", exp, "the ending this case should reach; change it when the run went the wrong way"),
                h("datalist#test-endings", endings.map((e) => h("option", { value: e }))),
                h("div.buttons", button("Save", () => nameE.value.trim() && exp.value.trim() && close({ name: nameE.value.trim(), expect: exp.value.trim() }), { class: "accent" }), button("Cancel", () => close(null))),
            ];
        });
        if (!got) return;
        await this.v.tests.addCase({ name: got.name, inputs: run.inputs, expect: got.expect });
    }
}

/* toWire is a kept run as the server reads it: its inputs without the
 * hashes the page keeps files under. */
export function toWire(run) {
    return { ...run, inputs: (run.inputs || []).map(({ blob, ...rest }) => rest) };
}

/* wants is what a test case expects, in a few words. */
function wants(c) {
    const n = c.assert?.length || 0;
    const parts = [c.expect || (c.expect_error ? `an error: ${c.expect_error}` : "")];
    if (n) parts.push(`${n} ${n === 1 ? "assertion" : "assertions"}`);
    return parts.filter(Boolean).join(", ");
}

/* TestsPane is the Tests tab: the flow's test set, kept in this browser
 * by the flow's name, and its last report. */
export class TestsPane {
    constructor(view) {
        this.v = view;
        this.cases = [];
        this.last = new Map();
        this.runs = new Map();
        this.list = h("table.rows");
        this.note = h("div.note");
        this.runBtn = button("▶ Run tests", () => this.run(), { class: "accent", title: "run every case through the flow and check its ending (dcide flow test)" });
        this.stopBtn = button("Stop", () => this.ctl?.abort(), { disabled: true });
        this.el = h(
            "div.testspane",
            h("div.row.wrap",
                this.runBtn, this.stopBtn,
                button("Use inputs", () => this.useInputs(), { title: "put the selected case's inputs in the Inputs list, to run it on its own" }),
                button("Show run", () => this.showRun(), { title: "show the selected case's last run in the Result tab" }),
                button("Expect…", () => this.expect(), { title: "change the ending the selected case should reach" }),
                button("Remove", () => this.remove()),
                h("span.grow"),
                button("Import…", () => this.importSet(), { title: "read a NAME.tests.json, with the files its cases name" }),
                button("Import folder…", () => this.importSet(true), { title: "read the test set in a folder, with the files and folders its cases name" }),
                button("Export", () => this.exportSet(), { title: "NAME.tests.json, as dcide flow test reads it (the files its cases name are not in it)" }),
            ),
            h("div.tablewrap", this.list),
            this.note,
        );
    }

    key() {
        return this.v.flow?.name || "";
    }

    async load() {
        this.sel = -1;
        this.last = new Map();
        this.runs = new Map();
        const rec = await store.get("tests", this.key());
        this.kept = !!rec;
        this.cases = rec?.cases || [];
        const rep = await store.get("reports", this.key());
        for (const r of rep?.results || []) this.last.set(r.case, r);
        this.render();
    }

    /* lend shows cases that are not kept here until one is changed: an
     * agent's test set. */
    lend(cases) {
        this.cases = cases;
        this.last = new Map();
        this.render();
    }

    async keep() {
        if (!this.key()) return;
        this.kept = true;
        await store.put("tests", this.key(), { flow: this.key(), cases: this.cases });
    }

    render() {
        fill(
            this.list,
            h("thead", h("tr", ["case", "inputs", "should end", "ended", "path"].map((t) => h("th", t)))),
            h("tbody", this.cases.map((c, i) => {
                const r = this.last.get(c.name);
                return h("tr", { class: `${i === this.sel ? "on" : ""} ${r ? (r.pass ? "pass" : "failed") : ""}`, onclick: () => {
                    this.sel = i;
                    this.render();
                }, ondblclick: () => this.showRun() },
                h("td", (r ? (r.pass ? "✓ " : "✗ ") : "") + c.name), h("td", inputNames(c.inputs)), h("td", wants(c)), h("td", { title: (r?.failures || []).join("\n") }, r ? r.error || r.got + (r.warnings?.length ? " ⚠" : "") : "", (r?.warnings || []).map((x) => h("div.small.warn", x)), r && !r.pass ? (r.failures || []).map((x) => h("div.small", x)) : null), h("td.small", (r?.path || []).join(" → ")));
            })),
        );
        const passed = [...this.last.values()].filter((r) => r.pass).length;
        this.note.textContent = this.cases.length ? (this.last.size ? `${passed} of ${this.cases.length} passed last time.` : `${this.cases.length} cases. ▶ Run tests runs them all.`) : "No tests yet: run the flow, then Save as test in the Result tab.";
        this.note.className = "note";
    }

    async addCase(c) {
        const i = this.cases.findIndex((x) => x.name === c.name);
        if (i >= 0) this.cases[i] = c;
        else this.cases.push(c);
        await this.keep();
        this.render();
        this.v.showPane("Tests");
        info(`saved the test ${c.name}, which should end ${c.expect}`);
    }

    selected() {
        const c = this.cases[this.sel];
        if (!c) status("Select a case first");
        return c;
    }

    async useInputs() {
        const c = this.selected();
        if (!c) return;
        const missing = await this.v.inputs.restore(c.inputs);
        if (missing.length) warn(`no longer kept in this browser: ${missing.join(", ")}`);
        this.v.showPane("Inputs");
    }

    showRun() {
        const c = this.selected();
        if (!c) return;
        const run = this.runs.get(c.name);
        if (!run) return status("Run the tests first: a case's run shows after");
        this.v.showRunResult(run);
    }

    async expect() {
        const c = this.selected();
        if (!c) return;
        const e = await prompt("Expect", `The ending ${c.name} should reach`, c.expect || "");
        if (!e?.trim()) return;
        c.expect = e.trim();
        await this.keep();
        this.render();
    }

    async remove() {
        const c = this.selected();
        if (!c) return;
        this.cases.splice(this.sel, 1);
        this.sel = -1;
        await this.keep();
        await store.removeUnusedBlobs();
        this.render();
    }

    async run() {
        if (this.ctl) return;
        if (!this.cases.length) return status("The test set is empty: Save as test from a run first");
        this.ctl = new AbortController();
        this.runBtn.disabled = true;
        this.stopBtn.disabled = false;
        this.v.busy(true);
        const prev = await store.get("reports", this.key());
        this.last = new Map();
        this.render();
        let done = 0;
        try {
            await withMedia(async (id) => {
                const cases = [];
                for (const c of this.cases) cases.push({ ...c, inputs: await this.v.apiInputs(c.inputs, id) });
                await stream("flows/test", { ...(await this.v.flowRequest()), cases, prev: prev || undefined, jobs: app.prefs.jobs }, async (m) => {
                    if (m.result) {
                        done++;
                        this.last.set(m.result.case, m.result);
                        if (m.run) {
                            const c = this.cases.find((x) => x.name === m.result.case);
                            m.run.inputs = c?.inputs || m.run.inputs;
                            this.runs.set(m.result.case, m.run);
                            await store.keepRun(m.run);
                        }
                        this.render();
                        this.note.textContent = `${done} of ${this.cases.length} run…`;
                    } else if (m.report) {
                        await store.put("reports", this.key(), m.report);
                        const ch = (m.changes || []).map((x) => (x.fixed ? `fixed: ${x.case}` : x.broken ? `broke: ${x.case} (${x.Was} → ${x.Now})` : x.new ? `new: ${x.case}` : `${x.case}: ${x.Was} → ${x.Now}`));
                        this.render();
                        this.note.textContent = `${m.report.passed} passed, ${m.report.failed} failed.${ch.length ? ` Since last time: ${ch.join("; ")}.` : ""}`;
                        this.note.className = m.report.failed ? "note error" : "note ok";
                        status(`Tests: ${m.report.passed} passed, ${m.report.failed} failed`);
                    } else if (m.progress) this.v.bar.show(m.progress);
                    else if (m.error) throw new Error(m.error);
                }, this.ctl.signal);
            });
        } catch (e) {
            if (e.name === "AbortError") this.note.textContent = "Stopped.";
            else {
                this.note.textContent = e.message;
                this.note.className = "note error";
                error(`tests: ${e.message}`);
            }
        } finally {
            this.ctl = null;
            this.runBtn.disabled = false;
            this.stopBtn.disabled = true;
            this.v.busy(false);
            this.v.history.refresh();
        }
    }

    exportSet() {
        if (!this.cases.length) return status("The test set is empty");
        const suite = { flow: `${this.key()}.flow.json`, cases: this.cases.map((c) => ({ ...c, inputs: (c.inputs || []).map(({ blob, ...rest }) => rest) })) };
        download(`${this.key()}.tests.json`, stringify(suite, 2) + "\n", "application/json");
    }

    async importSet(directory = false) {
        const files = await pickFiles(directory ? { directory } : { accept: ".json,image/*,audio/*,video/*,text/*" });
        const sets = files.filter((f) => f.name.endsWith(".tests.json"));
        const set = sets.find((f) => f.name === `${this.key()}.tests.json`) || sets[0] || (directory ? null : files.find((f) => f.name.endsWith(".json")));
        if (!set) return directory && files.length ? warn("the folder has no .tests.json file") : undefined;
        try {
            const suite = toPlain(parse(await set.text()));
            const items = pickedItems(files);
            const dir = items[files.indexOf(set)].path.split("/").slice(0, -1).join("/");
            const missing = [];
            const cases = [];
            for (const c of suite.cases || []) {
                const got = await namedInputs(items, dir, c.inputs, this.v.flow?.files, store.putBlob);
                missing.push(...got.missing);
                cases.push({ ...c, inputs: got.inputs });
            }
            this.cases = cases;
            await this.keep();
            this.render();
            if (missing.length) warn(`the test set names files not picked with it: ${[...new Set(missing)].join(", ")}; pick them together with the .tests.json, or import their folder`);
            status(`Read ${cases.length} cases`);
        } catch (e) {
            error(`import tests: ${e.message}`);
        }
    }
}

/* HistoryPane is the History tab: past runs, of this flow or every run
 * (the Ask tab's too), each shown, replayed, run again or compared. */
export class HistoryPane {
    constructor(view) {
        this.v = view;
        this.items = [];
        this.all = h("input", { type: "checkbox", checked: !!app.prefs.everyRun, onchange: () => {
            store.setPrefs({ everyRun: this.all.checked });
            this.refresh();
        } });
        this.list = h("table.rows");
        this.note = h("div.note");
        this.el = h(
            "div.historypane",
            h("div.row.wrap",
                h("label.inline", this.all, " Every run (the Ask tab's too)"),
                button("Show", () => this.show(), { title: "show the run in the Result tab, its path on the graph (or double-click)" }),
                button("Replay", () => this.replay(false), { title: "run it again through the flow as it is now, with the answers it had: where the flow changed, the model is asked" }),
                button("Run again", () => this.replay(true), { title: "run the same inputs through the flow as it is now, asking the model afresh" }),
                button("Compare…", () => this.compare(), { title: "how the selected run differs from the one in the Result tab: the path, and each step's answers" }),
                button("Delete", () => this.remove()),
                h("span.grow"),
                button("Clear history…", () => app.views.settings.clear(["history", "reports"], "the history: every run, and the test reports")),
            ),
            h("div.tablewrap", this.list),
            this.note,
        );
    }

    async refresh() {
        let runs = await store.all("history");
        const name = this.v.flow?.name;
        if (!this.all.checked) runs = runs.filter((r) => r.kind !== "ask" && r.name === name);
        runs.sort((a, b) => (a.id < b.id ? 1 : -1));
        this.items = runs.slice(0, 300);
        this.sel = -1;
        this.render();
        const total = await store.count("history");
        this.note.textContent = this.items.length ? `${this.items.length} of ${this.all.checked ? "every run" : "this flow's runs"}, newest first; ${total} kept in this browser (at most ${store.HistoryKeep}).` : "No runs yet: ▶ Run keeps each run here, in this browser.";
    }

    render() {
        fill(
            this.list,
            h("thead", h("tr", ["started", "flow", "inputs", "ended", "steps", "model"].map((t) => h("th", t)))),
            h("tbody", this.items.map((r, i) => {
                const o = outcome(r);
                let name = r.kind === "ask" ? `Ask: ${r.name}` : r.name;
                if (r.test) name += ` (test ${r.test})`;
                if (r.batch) name += " (each file)";
                return h("tr", { class: `${i === this.sel ? "on" : ""} ${o === "error" ? "failed" : o === "stopped" ? "dim" : ""}`, onclick: () => {
                    this.sel = i;
                    this.render();
                }, ondblclick: () => {
                    this.sel = i;
                    this.show();
                } }, h("td", when(r.started)), h("td", name), h("td", inputNames(r.inputs)), h("td", { title: (r.warnings || []).join("\n") }, ended(r)), h("td.num", String(r.steps?.length || 0)), h("td", r.model || ""));
            })),
        );
    }

    selected() {
        const r = this.items[this.sel];
        if (!r) status("Select a run first");
        return r;
    }

    async show() {
        const run = this.selected();
        if (!run) return;
        if (run.kind === "ask") return app.views.ask.showRun(run);
        if (run.name !== this.v.flow?.name) await this.v.openByName(run.name, run.flow);
        if (run.batch) await this.v.showBatch(run);
        else this.v.showRunResult(run);
    }

    async replay(fresh) {
        const run = this.selected();
        if (!run) return;
        if (run.kind === "ask") {
            await app.views.ask.showRun(run);
            return app.views.ask.run();
        }
        await this.v.runScript(fresh ? null : run.steps, run.inputs, run.id, run.given);
    }

    async compare() {
        const other = this.selected();
        const cur = this.v.result.run;
        if (!other) return;
        if (!cur) return status("Show a run in the Result tab first (run the flow, or Show one from here), then compare another with it");
        try {
            const r = await call("runs/compare", { body: { a: toWire(other), b: toWire(cur) } });
            await modal("Compare runs", () => h("pre.code.diff",
                h("div.del", `- ${other.id} (${outcome(other)}, ${when(other.started)})`),
                h("div.add", `+ ${cur.id} (${outcome(cur)}, ${when(cur.started)})`),
                h("div", " "),
                r.lines.map((l) => h(l.startsWith("- ") ? "div.del" : l.startsWith("+ ") ? "div.add" : "div", l)),
            ), { wide: true });
        } catch (e) {
            warn(e.message);
        }
    }

    async remove() {
        const run = this.selected();
        if (!run) return;
        await store.del("history", run.id);
        await store.removeUnusedBlobs();
        this.refresh();
    }
}

