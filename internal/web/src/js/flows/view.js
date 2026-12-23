/* The Flows tab: a library of flows (the built-in examples, and those kept
 * in this browser), the graph to build one on, the inspector beside it,
 * and under it the inputs, the result of a run, the tests and the
 * history. The same as dcide flow run and dcide flow test. */

import { APIError, call, stream, withMedia } from "../api.js";
import { app, error, info, status, warn } from "../app.js";
import { button, confirmDialog, copy, debounce, download, fill, h, pickFiles, prompt, select, tabs } from "../dom.js";
import { namedInputs, pickedItems } from "../files.js";
import { answerDialog } from "../human.js";
import { Inputs, Picture } from "../inputs.js";
import { fromPlain, parse, stringify, toPlain } from "../ojson.js";
import * as store from "../store.js";
import { ProgressBar } from "../progress.js";
import { EachChart } from "./chart.js";
import { eachRecords, namesFiles, textClash } from "./each.js";
import { Graph } from "./graph.js";
import { Inspector, kindLabel } from "./inspector.js";
import { callFlow, clone, EXT, fileText, forServer, normFlow, parseFlow, subflowNames } from "./model.js";
import { ended, HistoryPane, RunPane, TestsPane, toWire } from "./runs.js";

const UNDO = 100;
const AGGREGATE = "Aggregate results";

export class FlowsView {
    constructor() {
        this.flow = null;
        this.examples = [];
        this.undo = [];
        this.redo = [];
        this.resultPicture = new Picture();
        this.graph = new Graph({
            geometry: app.info.node,
            onselect: (id) => this.select(id),
            onchange: () => this.edited(true),
            onwire: (from, port, to) => this.wire(from, port, to),
        });
        this.inspector = new Inspector(this);
        this.inputs = new Inputs({
            flow: true,
            patterns: () => this.flow?.files || [],
            clash: (texts) => textClash(this.flow, texts),
            onselect: (i) => {
                const at = this.batch.findIndex((x) => x.file && x.file === this.inputs.files[i]);
                if (at >= 0 && at !== this.pinned) this.showItem(at);
            },
        });
        // The runs over each file, as the chart shows them, and which of
        // them the graph and the Result tab show (-1: the one running).
        this.batch = [];
        this.pinned = -1;
        this.chart = new EachChart({ onpick: (i) => this.pickItem(i), onclose: () => this.closeChart() });
        this.result = new RunPane(this);
        this.tests = new TestsPane(this);
        this.history = new HistoryPane(this);
        this.lib = h("ul.library");
        this.title = h("span.flowtitle");
        this.checkNote = h("span.checknote");
        this.runBtn = button("▶ Run", () => this.run(), { class: "accent", title: "run the flow over the inputs below (Ctrl+Enter); the path it takes lights up" });
        this.stopBtn = button("Stop", () => this.cancel(), { disabled: true, title: "stop the run (Esc)" });
        this.bar = new ProgressBar();
        this.humanBox = h("input", { type: "checkbox", title: "answer every question yourself in a dialog instead of the model, to try a flow's branches", onchange: (e) => import("../app.js").then((m) => m.setHuman(e.target.checked)) });
        app.onHuman.add((on) => (this.humanBox.checked = on));
        const group = (name, ...kids) => h("div.group", h("div.muted.small", name), h("div.row", kids));
        const exportSel = select([["", "Export ▾"], ["svg", "SVG drawing"], ["dot", "Graphviz DOT"], ["text", "As text"]], "", {
            class: "menu",
            onchange: (e) => {
                const v = e.target.value;
                e.target.value = "";
                if (v) this.export(v);
            },
        });
        const toolbar = h(
            "div.toolbar",
            group("File",
                button("New", () => this.newFlow(), { title: "a new flow: a start, one question, an end for each answer" }),
                button("Open…", () => this.importFiles(), { title: "read a NAME.flow.json, with the sample files it names (pick them together)" }),
                button("Open folder…", () => this.importFiles(true), { title: "read the flow in a folder, with its sub-flows, samples and test set" }),
                button("Save", () => this.save(), { title: "keep the flow in this browser (Ctrl+S)" }),
                button("Save as…", () => this.saveAs(), { title: "keep the flow in this browser under another name" }),
                button("Download", () => this.download(), { title: "save NAME.flow.json, as dcide flow run reads it" }),
            ),
            group("Build: add a node, then wire it",
                ["ask", "rule", "set", "jq", "flow", "each", "end"].map((k) => button(`+ ${kindLabel(k)}`, () => this.addNode(k), { class: "small", title: app.info.node_kinds.find((x) => x.kind === k)?.help })),
                button("Arrange", () => this.arrange(), { class: "small", title: "place the nodes in columns from the start" }),
                button("Fit", () => this.graph.fit(), { class: "small", title: "fit the flow in the view" }),
                button("−", () => this.graph.zoomBy(1 / 1.2), { class: "small icon", title: "zoom out (Ctrl+wheel)" }),
                button("+", () => this.graph.zoomBy(1.2), { class: "small icon", title: "zoom in (Ctrl+wheel)" }),
                button("↶", () => this.doUndo(), { class: "small icon", title: "undo (Ctrl+Z)" }),
                button("↷", () => this.doRedo(), { class: "small icon", title: "redo (Ctrl+Y)" }),
            ),
            group("Run", this.runBtn, this.stopBtn, h("label.inline", this.humanBox, " I answer")),
            group("Share",
                button("Copy command", () => this.copyCommand(), { title: "the dcide flow run command that runs this flow over these inputs" }),
                exportSel,
            ),
        );
        this.bottom = tabs([
            { name: "Inputs", content: this.inputs.el },
            { name: "Result", content: this.result.el },
            { name: "Tests", content: this.tests.el },
            { name: "History", content: this.history.el },
        ], { small: true, onselect: (n) => n === "History" && this.history.refresh() });
        const left = h("div.col.lib", h("h3", "Flows"), this.lib, h("div.muted.small", "Flows you save are kept in this browser; Download writes one as a file for dcide flow run."));
        this.banner = h("div.banner", { hidden: true, role: "status" });
        const center = h("div.col.canvas", this.banner, h("div.row.head", this.title, this.bar.el, h("span.grow"), this.checkNote), toolbar, this.graph.el, this.bottom.el);
        this.side = tabs([
            { name: "Flow", content: this.inspector.el },
            { name: AGGREGATE, content: this.chart.el },
        ], { small: true });
        this.el = h("div.view.flows", left, center, h("div.col.insp", this.side.el));
        this.closeChart();
        this.agent = null; // the agent's flow this one was opened from: {key, text, agent}
        this.lent = new Map(); // its sub-flows, by name
        this.checkSoon = debounce(() => this.runCheck(), 300);
        this.commitSoon = debounce(() => this.commit(), 400);
        this.el.addEventListener("keydown", (e) => this.key(e));
    }

    async init() {
        try {
            this.examples = await call("examples");
        } catch (e) {
            warn(`examples: ${e.message}`);
        }
        await this.refreshLibrary();
        const last = localStorage.getItem("dcide.flow");
        const saved = last && (await store.get("flows", last));
        if (saved) await this.setFlow(normFlow(saved.flow), { savedText: this.text(normFlow(saved.flow)) });
        else if (this.examples.length) await this.openExample(this.examples[0].name, { quiet: true });
        else await this.newFlow();
    }

    /* text is the flow as it is kept, to tell when it changed. */
    text(f = this.flow) {
        return f ? stringify(forServer(f, { keepBlobs: true })) : "";
    }

    dirty() {
        return this.flow && this.text() !== this.savedText;
    }

    renderTitle() {
        if (!this.flow) return;
        this.title.textContent = `${this.flow.name}${this.dirty() ? " •" : ""}`;
        this.title.title = this.dirty() ? "changed since it was saved: Save (Ctrl+S) keeps it in this browser" : "";
    }

    async refreshLibrary() {
        const saved = (await store.all("flows")).sort((a, b) => a.name.localeCompare(b.name));
        this.savedNames = saved.map((s) => s.name);
        const item = (name, sub, open, del) =>
            h("li", { class: this.flow?.name === name ? "on" : "", onclick: open, title: sub },
                h("span.name", name), h("span.muted.small", sub), del ? button("×", (e) => {
                    e.stopPropagation();
                    del();
                }, { class: "icon", title: "remove from this browser" }) : null);
        fill(
            this.lib,
            h("li.head", "Examples"),
            this.examples.map((e) => item(e.name, e.summary, () => this.openExample(e.name))),
            h("li.head", "In this browser"),
            saved.length ? saved.map((s) => item(s.name, s.flow?.summary || "", () => this.openSaved(s.name), () => this.deleteSaved(s.name))) : h("li.muted.small", "None yet: Save keeps the open flow here."),
        );
    }

    flowNames() {
        return [...new Set([...(this.savedNames || []), ...this.lent.keys(), ...this.examples.map((e) => e.name)])];
    }

    async confirmLeave() {
        if (!this.dirty()) return true;
        return confirmDialog("Unsaved changes", `${this.flow.name} has changes that are not saved. Leave them?`, "Leave them");
    }

    /* blobOf is an input's file, when this browser keeps it. */
    blobOf(i) {
        return i.blob ? store.getBlob(i.blob) : null;
    }

    async setFlow(f, { savedText, select: sel = "", quiet = false } = {}) {
        this.flow = f;
        this.agent = null;
        this.lent = new Map();
        this.lentKept = false;
        this.banner.hidden = true;
        this.savedText = savedText ?? "";
        this.undo = [];
        this.redo = [];
        this.committed = this.text();
        this.graph.lit = [];
        this.graph.litProb = new Map();
        this.graph.selected = "";
        this.result.clear();
        this.closeChart();
        this.inputs.clearAnswers();
        this.inputs.eachChosen = false;
        localStorage.setItem("dcide.flow", f.name);
        this.draw();
        this.unfitted = true;
        this.shown();
        this.select(sel);
        this.renderTitle();
        await this.tests.load();
        await this.runCheck();
        await this.refreshLibrary();
        if (!this.inputs.files.length && !this.inputs.hasText() && f.inputs?.length) await this.loadSampleInputs(true);
        this.history.refresh();
        if (!quiet) status(`Opened ${f.name}`);
    }

    async openFlow(v, { select: sel = "", unsaved = false } = {}) {
        if (!(await this.confirmLeave())) return;
        const f = normFlow(v);
        if (unsaved && f.inputs?.length) await this.inputs.restore(f.inputs);
        await this.setFlow(f, { select: sel, savedText: unsaved ? "" : undefined });
        if (unsaved) {
            const n = f.nodes.find((x) => x.kind === sel) || f.nodes.find((x) => x.kind === "ask");
            if (n) this.select(n.id);
        }
    }

    /* openAgent opens a flow an agent made, unsaved, with what it ran on
     * (records), its sub-flows, its test cases and its last run. It says
     * whether it was opened: changes here that are not saved come first. */
    async openAgent({ key, doc, agent, records, cases, run }, force = false) {
        if (this.ctl) {
            status("Wait for your run to end, or stop it, then open the agent's flow");
            return false;
        }
        if (!force && !(await this.confirmLeave())) return false;
        const f = clone(doc.flow);
        for (const i of f.inputs) {
            const r = i.path && records.find((x) => x.blob && x.path === i.path.split("/").pop());
            if (r) i.blob = r.blob;
        }
        if (records.length) await this.inputs.restore(records);
        else this.inputs.clear();
        const texts = records.filter((r) => !r.blob);
        if (texts.length > 1) info(`${doc.name} ran on ${texts.length} texts; the Inputs list holds one, the last. Run again uses them all.`);
        await this.setFlow(f, { savedText: "", quiet: true });
        this.inputs.setTogether(true); // the agent's run read them all
        this.agent = { key, agent, text: agentText(doc) };
        this.lent = new Map([...doc.subflows].map(([file, sub]) => [flowName(file), sub]));
        if (cases.length && !this.tests.kept) this.tests.lend(cases);
        else if (cases.length) info(`the test set you keep for ${f.name} is shown, not the agent's`);
        if (run) this.showRunResult(run);
        this.shown();
        status(`Opened ${f.name}, as ${agent} left it: Save keeps your copy in this browser, Download gives the file`);
        return true;
    }

    /* agentChanged hears of the flows agents have now: when the one opened
     * here has another version, the person chooses; nothing is replaced. */
    agentChanged(uses) {
        const use = this.agent && uses.find((u) => u.key === this.agent.key);
        if (!use?.doc.flow) return;
        const text = agentText(use.doc);
        if (text === this.agent.text) return;
        const keep = () => {
            this.agent.text = text;
            this.banner.hidden = true;
        };
        fill(this.banner, h("span", `${this.agent.agent} has changed ${use.doc.name} since you opened it.${this.dirty() ? " Your copy is not saved." : ""}`), h("span.grow"),
            button("Load the agent's", () => app.views.agent.reopen(use).catch((e) => error(e.message)), { title: "open its version in place of yours" }),
            button("Keep mine", keep, { title: "go on with your version" }),
            button("Save mine as…", async () => {
                if (await this.saveAs()) this.banner.hidden = true;
            }, { title: "keep yours under another name" }));
        this.banner.hidden = false;
    }

    async openSaved(name) {
        if (name === this.flow?.name && !this.dirty()) return;
        if (!(await this.confirmLeave())) return;
        const rec = await store.get("flows", name);
        if (!rec) return warn(`${name} is not kept in this browser any more`);
        const f = normFlow(rec.flow);
        this.inputs.clear();
        await this.setFlow(f, { savedText: this.text(f) });
    }

    /* openByName opens a flow by name: kept, an example, or fallback (a
     * run's copy of it). */
    async openByName(name, fallback) {
        if (this.savedNames?.includes(name)) return this.openSaved(name);
        if (this.examples.some((e) => e.name === name)) return this.openExample(name);
        if (fallback && (await this.confirmLeave())) await this.setFlow(normFlow(fallback), { savedText: "" });
    }

    async deleteSaved(name) {
        if (!(await confirmDialog("Remove the flow", `Remove ${name} from this browser, with its tests? Download it first to keep a copy.`, "Remove"))) return;
        await store.del("flows", name);
        await store.del("tests", name);
        await store.del("reports", name);
        await store.removeUnusedBlobs();
        if (this.flow?.name === name) this.savedText = "";
        await this.refreshLibrary();
        this.renderTitle();
    }

    /* exampleInputs are a built-in example's inputs, their files kept in
     * this browser. */
    async exampleInputs(ex, ins, patterns) {
        const items = ex.files.map((path) => ({ path, load: async () => {
            const blob = await call(`examples/${encodeURIComponent(ex.name)}/${path.split("/").map(encodeURIComponent).join("/")}`, { raw: true }).then((r) => r.blob());
            return new File([blob], path.split("/").pop(), { type: blob.type });
        } }));
        return (await namedInputs(items, "", ins, patterns, store.putBlob)).inputs;
    }

    async openExample(name, { quiet = false } = {}) {
        const ex = this.examples.find((e) => e.name === name);
        if (!ex) return;
        if (!(await this.confirmLeave())) return;
        try {
            const text = await call(`examples/${encodeURIComponent(name)}/${encodeURIComponent(ex.flow)}`, { raw: true }).then((r) => r.text());
            const f = parseFlow(text);
            f.inputs = await this.exampleInputs(ex, f.inputs, f.files);
            if (ex.tests && !(await store.get("tests", f.name))) {
                const suite = toPlain(parse(await call(`examples/${encodeURIComponent(name)}/${encodeURIComponent(ex.tests)}`, { raw: true }).then((r) => r.text())));
                const cases = [];
                for (const c of suite.cases || []) cases.push({ ...c, inputs: await this.exampleInputs(ex, c.inputs, f.files) });
                await store.put("tests", f.name, { flow: f.name, cases });
            }
            this.inputs.clear();
            const subs = new Map();
            for (const file of ex.files.filter((x) => x.endsWith(EXT) && x !== ex.flow)) {
                subs.set(flowName(file), parseFlow(await call(`examples/${encodeURIComponent(name)}/${encodeURIComponent(file)}`, { raw: true }).then((r) => r.text())));
            }
            await this.setFlow(f, { savedText: this.text(f), quiet });
            this.lent = subs;
            this.example = name;
        } catch (e) {
            error(`example ${name}: ${e.message}`);
        }
    }

    async newFlow() {
        if (!(await this.confirmLeave())) return;
        const name = await prompt("New flow", "Name", "my-flow");
        if (!name?.trim()) return;
        try {
            const r = await callFlow("flows/edit", { op: "new", name: name.trim() });
            this.inputs.clear();
            await this.setFlow(r.flow, { select: "" });
        } catch (e) {
            error(e.message);
        }
    }

    async save() {
        if (!this.flow) return false;
        this.commit();
        if (!this.flow.name) {
            status("Give the flow a name first");
            return false;
        }
        if (this.agent && !this.agent.kept) {
            // Not opened from what is kept here: it may be another flow.
            const was = await store.get("flows", this.flow.name);
            if (was && stringify(was.flow) !== stringify(forServer(this.flow, { keepBlobs: true })) && !(await confirmDialog("Replace", `Another version of ${this.flow.name} is kept in this browser: replace it with this one? Save as… keeps both.`, "Replace"))) return false;
            this.agent.kept = true;
            if (this.tests.cases.length && !this.tests.kept) await this.tests.keep();
        }
        if (!this.lentKept) {
            this.lentKept = true;
            for (const [name, sub] of this.lent) {
                if (await store.get("flows", name)) info(`${name}, which ${this.flow.name} runs, is kept in this browser already: yours was left as it is`);
                else await store.put("flows", name, { name, flow: forServer(sub), saved: new Date().toISOString() });
            }
        }
        const kept = this.examples.some((e) => e.name === this.flow.name) && !this.savedNames?.includes(this.flow.name);
        if (kept) info(`${this.flow.name} is kept in this browser now; the built-in example stays as it was`);
        await store.put("flows", this.flow.name, { name: this.flow.name, flow: forServer(this.flow, { keepBlobs: true }), saved: new Date().toISOString() });
        this.savedText = this.text();
        localStorage.setItem("dcide.flow", this.flow.name);
        await this.refreshLibrary();
        this.renderTitle();
        status(`Saved ${this.flow.name} in this browser`);
        return true;
    }

    async saveAs() {
        const name = await prompt("Save as", "Name", this.flow.name);
        if (!name?.trim()) return false;
        const old = this.flow.name;
        this.flow.name = name.trim();
        if (await store.get("flows", this.flow.name)) {
            if (!(await confirmDialog("Replace", `${this.flow.name} is kept already: replace it?`, "Replace"))) {
                this.flow.name = old;
                return false;
            }
        }
        if (this.agent) this.agent.kept = false;
        const tests = await store.get("tests", old);
        if (tests && !(await store.get("tests", this.flow.name))) await store.put("tests", this.flow.name, { ...tests, flow: this.flow.name });
        const ok = await this.save();
        await this.tests.load();
        this.inspector.show(this.graph.selected);
        return ok;
    }

    download() {
        this.commit();
        download(`${this.flow.name}${EXT}`, fileText(this.flow), "application/json");
        if (this.flow.inputs?.some((i) => i.blob)) info("the flow's sample files are named by their names: put them beside the flow file to run it with dcide flow run");
    }

    async importFiles(directory = false) {
        const files = await pickFiles(directory ? { directory } : { accept: ".json,image/*,audio/*,video/*,text/*,.pdf,.docx" });
        const flows = files.filter((f) => f.name.endsWith(EXT));
        const top = files[0]?.webkitRelativePath?.split("/")[0];
        // A folder's own flow is called as it is, or runs the others in it.
        let ff = flows.find((f) => f.name === top + EXT);
        if (!ff && flows.length > 1) {
            const texts = await Promise.all(flows.map((f) => f.text()));
            ff = flows.find((f) => !texts.some((t) => t.includes(`"${f.name}"`)));
        }
        ff ||= flows[0] || (directory ? null : files.find((f) => f.name.endsWith(".json")));
        if (!ff) return directory && files.length ? warn(`${top} has no ${EXT} file`) : undefined;
        if (!(await this.confirmLeave())) return;
        try {
            const f = parseFlow(await ff.text());
            const items = pickedItems(files);
            const dir = items[files.indexOf(ff)].path.split("/").slice(0, -1).join("/");
            const { inputs, missing } = await namedInputs(items, dir, f.inputs, f.files, store.putBlob);
            f.inputs = inputs;
            const subs = new Map();
            for (const file of flows) if (file !== ff) subs.set(flowName(file.name), parseFlow(await file.text()));
            if (missing.length) warn(`the flow names sample files not picked with it: ${missing.join(", ")}`);
            this.inputs.clear();
            await this.setFlow(f, { savedText: "" });
            this.lent = subs;
            await this.runCheck();
            const set = files.find((x) => x.name === `${f.name}.tests.json`);
            if (set && !this.tests.kept) {
                const cases = [];
                for (const c of toPlain(parse(await set.text())).cases || []) cases.push({ ...c, inputs: (await namedInputs(items, dir, c.inputs, f.files, store.putBlob)).inputs });
                this.tests.lend(cases);
            }
            status(`Read ${ff.name}: Save keeps it in this browser`);
        } catch (e) {
            error(`open ${ff.name}: ${e.message}`);
        }
    }

    /* shown is called when the tab shows: a graph drawn while hidden is
     * fitted to the view now. */
    shown() {
        if (this.unfitted) requestAnimationFrame(() => {
            if (this.graph.svg.getBoundingClientRect().width) {
                this.graph.fit();
                this.unfitted = false;
            }
        });
    }

    /* Editing. */

    draw() {
        this.graph.draw(this.flow);
    }

    select(id) {
        this.graph.selected = id || "";
        this.draw();
        this.inspector.show(this.graph.selected);
        if (id) this.side.select("Flow");
    }

    /* edited is called after any change to the flow: it is kept for undo
     * once things are quiet (at once when now), and checked. */
    edited(now = false) {
        if (now) this.commit();
        else this.commitSoon();
        this.checkSoon();
        this.renderTitle();
        if (now) this.draw();
    }

    commit() {
        const t = this.text();
        if (t === this.committed) return;
        this.undo.push(this.committed);
        if (this.undo.length > UNDO) this.undo.shift();
        this.redo = [];
        this.committed = t;
        this.renderTitle();
    }

    restore(text) {
        this.flow = parseFlow(text);
        this.committed = text;
        if (!this.flow.nodes.some((n) => n.id === this.graph.selected)) this.graph.selected = "";
        this.draw();
        this.inspector.show(this.graph.selected);
        this.renderTitle();
        this.checkSoon();
    }

    doUndo() {
        this.commit();
        if (!this.undo.length) return status("Nothing to undo");
        this.redo.push(this.committed);
        this.restore(this.undo.pop());
    }

    doRedo() {
        if (!this.redo.length) return status("Nothing to redo");
        this.undo.push(this.committed);
        this.restore(this.redo.pop());
    }

    async runCheck() {
        if (!this.flow) return;
        try {
            this.check = await call("flows/check", { body: { flow: forServer(this.flow) } });
        } catch (e) {
            this.check = { issues: [{ message: e.message }], runs: false, endings: [] };
        }
        const issues = new Map();
        for (const i of this.check.issues || []) if (i.node && (!i.warning || !issues.has(i.node))) issues.set(i.node, i.warning ? "warning" : "error");
        this.graph.issues = issues;
        this.draw();
        this.inputs.defaultEach(!namesFiles(this.flow));
        const errs = (this.check.issues || []).filter((i) => !i.warning).length;
        const warns = (this.check.issues || []).length - errs;
        this.checkNote.textContent = errs ? `✗ ${errs} problem${errs === 1 ? "" : "s"} stop it running` : warns ? `✓ runs · ${warns} warning${warns === 1 ? "" : "s"}` : "✓ runs";
        this.checkNote.className = errs ? "checknote error" : "checknote ok";
        this.checkNote.title = (this.check.issues || []).map((i) => `${i.node ? `${i.node}: ` : ""}${i.message}`).join("\n");
        this.checkNote.onclick = () => {
            this.select("");
            this.side.select("Flow");
        };
        if (this.graph.selected) this.inspector.showIssues();
        else this.inspector.show("");
    }

    /* change sends the flow to flows/edit for op, and takes back what it
     * answers. */
    async change(op, extra) {
        this.commit();
        try {
            const r = await callFlow("flows/edit", { op, flow: forServer(this.flow, { keepBlobs: true }), ...extra });
            const blobs = new Map((this.flow.inputs || []).map((i) => [i.name, i.blob]));
            r.flow.inputs = (r.flow.inputs || []).map((i) => ({ ...i, blob: blobs.get(i.name) }));
            this.flow = r.flow;
            this.edited(true);
            return r;
        } catch (e) {
            warn(`${op}: ${e.message}`);
            return null;
        }
    }

    async addNode(kind) {
        const c = this.graph.center();
        const r = await this.change("add", { kind, id: this.graph.selected, x: c.x - app.info.node.width / 2, y: c.y - app.info.node.height / 2 });
        if (r) this.select(r.id);
    }

    async removeNode(id) {
        const n = this.flow.nodes.find((x) => x.id === id);
        if (!n || n.kind === "start") return;
        if (await this.change("remove", { id })) this.select("");
    }

    async renameNode(id, to) {
        const r = await this.change("rename", { id, to });
        if (r) this.select(to);
        return !!r;
    }

    wire(from, port, to) {
        const n = this.flow.nodes.find((x) => x.id === from);
        if (!n) return;
        if (port === -1 || !n.branches || port >= n.branches.length) n.next = to || undefined;
        else n.branches[port].to = to;
        this.edited(true);
        this.inspector.show(this.graph.selected);
    }

    async arrange() {
        this.commit();
        try {
            const f = await callFlow("flows/layout", { flow: forServer(this.flow, { keepBlobs: true }), force: true }, null);
            for (const n of f.nodes) {
                const m = this.flow.nodes.find((x) => x.id === n.id);
                if (m) [m.x, m.y] = [n.x, n.y];
            }
            this.edited(true);
            this.graph.fit();
        } catch (e) {
            warn(`arrange: ${e.message}`);
        }
    }

    subflowEndings(n) {
        if (!n?.flow) return [];
        const name = n.flow.split("/").pop().replace(/\.flow\.json$|\.json$/, "");
        return this.subflowCache?.get(name)?.nodes.filter((m) => m.kind === "end" && m.ending).map((m) => m.ending) || [];
    }

    async loadSubflows() {
        this.subflowCache = this.subflowCache || new Map();
        const out = {};
        const seen = new Set();
        const want = [...subflowNames(this.flow)];
        while (want.length) {
            const file = want.shift();
            const name = file.replace(/\.flow\.json$|\.json$/, "");
            if (seen.has(name)) continue;
            seen.add(name);
            let f = this.lent.get(name) || null;
            const rec = f ? null : await store.get("flows", name);
            if (f) f = normFlow(forServer(f));
            else if (rec) f = normFlow(rec.flow);
            else if (this.examples.some((e) => e.name === name)) {
                const ex = this.examples.find((e) => e.name === name);
                f = parseFlow(await call(`examples/${encodeURIComponent(name)}/${encodeURIComponent(ex.flow)}`, { raw: true }).then((r) => r.text()));
            }
            if (!f) continue;
            this.subflowCache.set(name, f);
            out[`${name}${EXT}`] = forServer(f);
            want.push(...subflowNames(f));
        }
        return out;
    }

    async flowRequest() {
        this.commit();
        return { flow: forServer(this.flow), subflows: await this.loadSubflows(), ...this.inputs.mediaOptions() };
    }

    /* apiInputs are kept inputs as a request takes them. */
    async apiInputs(records, id) {
        const out = [];
        for (const i of records || []) {
            if (i.blob) {
                const f = await store.getBlob(i.blob);
                if (!f) throw new Error(`${i.name || i.path} is no longer kept in this browser`);
                out.push({ name: i.name || i.path, media: await id(f, i.name || i.path), kind: i.kind, item: i.item });
            } else if (i.path) throw new Error(`${i.path} is a file this browser does not have: open the flow again with its files`);
            else out.push({ name: i.name || "text", text: i.text ?? "", kind: i.kind });
        }
        return out;
    }

    async loadSampleInputs(quiet = false) {
        const missing = await this.inputs.restore(this.flow.inputs || []);
        if (missing.length) warn(`sample inputs no longer kept in this browser: ${missing.join(", ")}`);
        if (!quiet) this.showPane("Inputs");
    }

    async saveSampleInputs() {
        const rec = await this.inputs.record();
        if (!rec.length) return warn("add inputs first: files, or text");
        this.flow.inputs = rec;
        this.edited(true);
        this.inspector.show(this.graph.selected);
        status(`The flow keeps ${rec.length} sample inputs; Save keeps them in this browser`);
    }

    showPane(name) {
        this.bottom.select(name);
    }

    /* Running. */

    busy(on) {
        this.runBtn.disabled = on;
        this.stopBtn.disabled = !on;
        this.tests.runBtn.disabled = on;
        if (on) this.bar.start("sending the inputs");
        else this.bar.stop();
    }

    cancel() {
        this.ctl?.abort();
        this.tests.ctl?.abort();
    }

    run() {
        return this.inputs.eachMode() ? this.runEach() : this.runScript(null, null, "");
    }

    /* ready checks the flow runs, and its inputs when they are the Inputs
     * list's; it says what is wrong when not. */
    async ready(inputs = true) {
        this.commit();
        await this.runCheck();
        if (!this.check?.runs) {
            const first = (this.check?.issues || []).find((i) => !i.warning);
            if (first?.node) this.select(first.node);
            status(`The flow does not run yet: ${first?.message || "see its checks"}`);
            return false;
        }
        const msg = inputs ? this.inputs.check() : "";
        if (msg) {
            this.showPane("Inputs");
            status(msg);
        }
        return !msg;
    }

    /* runScript runs the flow over records (null: the Inputs list, all of
     * it together), replaying script first: a fork, or a replay of parent. */
    async runScript(script, records, parent, vars) {
        if (this.ctl || !(await this.ready(!records))) return;
        if (!records) {
            await this.inputs.ready();
            records = await this.inputs.record();
            // One file is each file: a node can call it the item.
            if (this.inputs.files.length === 1) [records] = eachRecords(records);
            this.closeChart();
            this.inputs.clearAnswers();
        }
        if (!records.length) {
            this.showPane("Inputs");
            return status("Add the inputs to run the flow over: files, or text");
        }
        this.begin(records);
        this.showPane("Result");
        let run = null;
        try {
            run = await this.runOne({ ...(await this.flowRequest()), vars }, script, records, { parent });
            this.result.show(run);
            this.light(run, 0);
            if (run.error) {
                status(`${this.flow.name} stopped: ${run.error}`);
                if (!run.stopped) error(`flow ${this.flow.name}: ${run.error}`);
            } else status(`${this.flow.name} ended ${ended(run)} after ${run.steps.length} steps (${Number(run.seconds).toFixed(1)} s)`);
        } catch (e) {
            if (e.name === "AbortError") {
                this.result.failed("Stopped.");
                status("Stopped");
            } else {
                this.result.failed(e.message);
                if (!(e instanceof APIError && e.body?.input)) error(`flow: ${e.message}`);
                else warn(e.message);
            }
        } finally {
            this.finish();
        }
    }

    begin(records) {
        this.ctl = new AbortController();
        this.busy(true);
        status(`Running ${this.flow.name}…`);
        this.pinned = -1;
        this.chart.select(-1);
        this.follow(records);
    }

    /* follow clears the graph and the Result tab for a run beginning. */
    follow(records) {
        this.lastInputs = records;
        this.result.start(records);
        this.graph.lit = [];
        this.graph.litProb = new Map();
        this.graph.running = "";
        this.draw();
    }

    finish() {
        this.ctl = null;
        this.busy(false);
        this.graph.running = "";
        this.draw();
        this.history.refresh();
        app.refreshStatus?.();
    }

    /* runOne is one run over records, kept in the history: base is what
     * flowRequest gives. */
    async runOne(base, script, records, { parent, batch } = {}) {
        let human = app.human ? [...(script || [])] : null;
        let run = null;
        for (;;) {
            let pending = null;
            await withMedia(async (id) => {
                const inputs = await this.apiInputs(records, id);
                if (this.pinned < 0) this.follow(records);
                await stream("flows/run", { ...base, inputs, script: human || script || undefined, human: !!human, parent: parent || undefined, fork_step: parent ? (script || []).length : undefined, batch }, (m) => {
                    if (m.step && this.pinned < 0) this.onStep(m.step);
                    if (m.progress) this.bar.show(m.progress);
                    if (m.run) [run, pending] = [m.run, m.pending || null];
                    if (m.error) throw new Error(m.error);
                }, this.ctl.signal);
            });
            if (!pending) break;
            if (!this.flow.nodes.some((n) => n.id === pending.node)) throw new Error(`answering a sub-flow's questions yourself is not supported here: ${pending.node} is in a sub-flow`);
            const answers = await answerDialog(`Answer: ${pending.title || pending.node}`, `You answer for the ${pending.node} node (I answer); the run goes on from your answers.${pending.inputs?.length ? ` It reads ${pending.inputs.join(", ")}.` : ""}`, this.asked(pending), { about: pending.about });
            if (!answers) {
                run.error = "not answered: the question dialog was closed";
                run.stopped = true;
                break;
            }
            human = [...run.steps, { node: pending.node, kind: "ask", answers: toPlain(answers), edited: true }];
        }
        if (!run) throw new Error("the server stopped answering");
        if (human) for (const s of run.steps) if (s.kind === "ask" && s.replayed) s.replayed = false;
        run.inputs = records;
        await store.keepRun(run);
        return run;
    }

    /* asked are the questions the person answers: the node's, with what
     * its templates came to. */
    asked(pending) {
        const qs = this.flow.nodes.find((n) => n.id === pending.node).questions;
        return stringify(qs).includes("{{") && pending.questions ? fromPlain(pending.questions) : qs;
    }

    /* runEach runs the flow over each file in the Inputs list on its own,
     * a bar in the chart and a line in the list as each finishes. */
    async runEach() {
        if (this.ctl || !(await this.ready())) return;
        await this.inputs.ready();
        const files = [...this.inputs.files];
        const each = eachRecords(await this.inputs.record());
        const batch = `${new Date().toISOString().replace(/\D/g, "").slice(0, 14)}-${Math.random().toString(16).slice(2, 8)}`;
        this.begin(each[0]);
        this.inputs.clearAnswers();
        this.batch = [];
        this.openChart(each.length);
        this.showPane("Inputs");
        const began = Date.now();
        let failed = 0, stopped = false;
        try {
            const base = await this.flowRequest();
            for (let i = 0; i < each.length && !stopped; i++) {
                const item = { name: files[i].name, file: files[i], run: null, error: "" };
                this.bar.count(i, each.length, item.name);
                status(`Running ${this.flow.name} over ${item.name} (${i + 1} of ${each.length})…`);
                try {
                    item.run = await this.runOne(base, null, each[i], { batch });
                    item.error = item.run.stopped ? "" : item.run.error || "";
                    stopped = !!item.run.stopped;
                } catch (e) {
                    if (e.name === "AbortError") throw e;
                    item.error = e.message;
                }
                if (item.error) {
                    failed++;
                    error(`${item.name}: ${item.error}`);
                }
                this.addItem(item);
            }
        } catch (e) {
            if (e.name === "AbortError") stopped = true;
            else {
                this.result.failed(e.message);
                error(`flow: ${e.message}`);
                failed = each.length;
            }
        } finally {
            this.finish();
        }
        const n = this.batch.length;
        if (n) this.chart.done();
        else this.closeChart();
        if (stopped && !n) this.result.failed("Stopped.");
        if (stopped) status(`Stopped after ${n} of ${each.length} files`);
        else status(`Ran ${this.flow.name} over ${n} files in ${((Date.now() - began) / 1000).toFixed(1)} s${failed ? `; ${failed} failed (see the log)` : ""}`);
        if (this.pinned < 0 && n) {
            const i = this.batch.findIndex((x) => x.file === this.inputs.selectedFile());
            this.showItem(Math.max(i, 0));
        }
    }

    addItem(item) {
        this.batch.push(item);
        this.chart.add(item);
        const at = this.inputs.files.indexOf(item.file);
        if (at >= 0) this.inputs.setAnswer(at, item.error ? "failed" : ended(item.run));
    }

    /* showItem shows the run of the batch's file i: its bar, its path on
     * the graph, its steps in the Result tab. */
    showItem(i) {
        const it = this.batch[i];
        if (!it) return;
        this.pinned = i;
        this.chart.select(i);
        if (it.run) {
            this.lastInputs = it.run.inputs;
            this.result.show(it.run);
            this.light(it.run, 0);
            return;
        }
        this.result.clear();
        this.result.failed(`${it.name}: ${it.error}`);
        this.graph.lit = [];
        this.graph.litProb = new Map();
        this.draw();
    }

    /* pickItem is a click on a bar: its run in the Result tab, and its
     * file selected in the Inputs list, when it is still there. */
    pickItem(i) {
        const at = this.inputs.files.indexOf(this.batch[i].file);
        if (at >= 0) this.inputs.selectIndex(at);
        this.showItem(i);
        this.showPane("Result");
        this.bottom.el.scrollIntoView({ block: "nearest" }); // in a narrow window, where the panels stack
    }

    /* openChart shows the aggregate results of total runs, beside the
     * graph; closeChart leaves the panel to the flow again. */
    openChart(total) {
        this.chart.start(this.flow, this.check?.endings, total);
        this.side.strip.hidden = false;
        this.side.select(AGGREGATE);
    }

    closeChart() {
        this.chart.clear();
        this.side.strip.hidden = true;
        this.side.select("Flow");
        this.batch = [];
    }

    /* showBatch shows a kept run among those made with it. */
    async showBatch(run) {
        if (this.ctl) return status("Wait for the run to end, or stop it");
        const runs = (await store.all("history")).filter((r) => r.batch === run.batch).sort((a, b) => new Date(a.started) - new Date(b.started));
        this.batch = [];
        this.openChart(runs.length);
        for (const r of runs) {
            const record = r.inputs?.[0] || {};
            const item = { name: record.name || record.path || "file", run: r, error: r.stopped ? "" : r.error || "" };
            item.file = this.inputs.files.find((f) => f.name === item.name) || null;
            this.batch.push(item);
        }
        this.chart.addAll(this.batch);
        this.showItem(runs.findIndex((r) => r.id === run.id));
        this.showPane("Result");
    }

    onStep(s) {
        this.result.addStep(s);
        this.graph.lit.push(s.node);
        if (s.prob != null && s.next) this.graph.litProb.set(`${s.node}>${s.next}`, s.prob);
        this.graph.running = s.next || "";
        this.draw();
    }

    /* light lights a run's path, up to step upto (0: all of it). */
    light(run, upto) {
        const steps = upto > 0 ? run.steps.slice(0, upto) : run.steps;
        this.graph.lit = steps.map((s) => s.node);
        this.graph.litProb = new Map();
        for (const s of steps) if (s.prob != null && s.next) this.graph.litProb.set(`${s.node}>${s.next}`, s.prob);
        this.graph.running = "";
        this.draw();
    }

    showRunResult(run) {
        this.lastInputs = run.inputs;
        this.result.show(run);
        this.light(run, 0);
        this.showPane("Result");
    }

    async copyCommand() {
        const parts = ["dcide", "flow", "run", shq(`${this.flow.name}${EXT}`)];
        if (this.inputs.eachMode()) parts.push("--each");
        const whole = this.inputs.whole();
        for (const root of whole) parts.push(shq(`./${root}`));
        const alone = new Set(this.inputs.files.filter((f) => !whole.includes(f.root)).map((f) => f.name));
        for (const i of await this.inputs.record()) if (!i.blob || alone.has(i.name)) parts.push(i.blob ? shq(i.name) : `--state ${shq(i.text)}`);
        const cmd = parts.join(" ");
        if (await copy(cmd)) status(`Copied: ${cmd}`);
    }

    async export(format) {
        try {
            const resp = await call("flows/export", { body: { flow: forServer(this.flow), format, path: this.graph.lit }, raw: true });
            const ext = { svg: "svg", dot: "dot", text: "txt" }[format];
            download(`${this.flow.name}.${ext}`, await resp.blob());
        } catch (e) {
            error(`export: ${e.message}`);
        }
    }

    key(e) {
        if (e.target.closest("input, textarea, select, [contenteditable]")) return;
        const mod = e.ctrlKey || e.metaKey;
        if ((e.key === "Delete" || e.key === "Backspace") && this.graph.selected) {
            this.removeNode(this.graph.selected);
        } else if (mod && e.key.toLowerCase() === "z" && !e.shiftKey) this.doUndo();
        else if (mod && (e.key.toLowerCase() === "y" || (e.key.toLowerCase() === "z" && e.shiftKey))) this.doRedo();
        else return;
        e.preventDefault();
    }

    /* For saving a flow with an ask (.dcide): not needed; a clone. */
    snapshot() {
        return clone(this.flow);
    }

    toWire(run) {
        return toWire(run);
    }
}

/* agentText is an agent's flow as text, sub-flows and all, to tell its
 * versions apart. */
function agentText(doc) {
    return stringify([forServer(doc.flow), [...doc.subflows].map(([k, f]) => [k, forServer(f)])]);
}

const flowName = (file) => file.replace(/\.flow\.json$|\.json$/, "");

function shq(s) {
    return /^[\w@%+=:,./-]+$/.test(s) ? s : `'${String(s).replace(/'/g, "'\\''")}'`;
}
