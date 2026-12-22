/* The Agent tab: what AI agents do with dcide over MCP, as they do it. On
 * the left the calls, newest first, or the flows the agents made; on the
 * right the one selected. It only watches: nothing here reaches the agent.
 * What the agent made can be taken over, in the Ask and Flows tabs. */

import { APIError, call, lines } from "../api.js";
import { Results } from "../answers.js";
import { app, error, info, status, warn } from "../app.js";
import { button, copy, download, fill, h, select, when } from "../dom.js";
import { Graph } from "../flows/graph.js";
import { fileText } from "../flows/model.js";
import { RunPane } from "../flows/runs.js";
import { scalar } from "../human.js";
import { Picture } from "../inputs.js";
import { putBlob } from "../store.js";
import { Feed, filters, flowKey, matches, outcome, over, plural, readLine, resultOf, runs, tail, title } from "./feed.js";

const PICTURE = /\.(png|jpe?g|gif|webp|bmp|tiff?)$/i;
const SILENT = 35_000; // ms without a line (one comes every 10 s) before the connection is taken for lost
const KEEP_FILES = 40;

const MARKS = { waiting: "·", running: "▸", done: "✓", failed: "✗", cancelled: "–" };

const isPicture = (i) => i.kind === "image" || PICTURE.test(i.name || "");

export class AgentView {
    constructor() {
        this.feed = new Feed();
        this.sel = ""; // a call's id
        this.selFlow = ""; // a flow's key, while the flows are listed
        this.mode = "calls";
        this.follow = true;
        this.behind = 0; // calls begun since following stopped
        this.state = app.info.activity ? "connecting" : "off";
        this.files = new Map(); // "call/input" -> promise of a File
        this.onnews = () => {};

        this.note = h("div.note");
        this.followBtn = button("Follow", () => this.setFollow(true), { class: "small", title: "keep the newest call selected; selecting an older one stops it (End)" });
        this.clearBtn = button("Clear", () => this.clear(), { class: "small", title: "let go of the calls that have ended, here and in the window; runs stay in the history" });
        this.modes = h("div.seg", ["calls", "flows"].map((m) => button(m === "calls" ? "Activity" : "Flows", () => this.setMode(m), { class: "small", dataset: { mode: m }, title: m === "calls" ? "each thing agents asked, newest first" : "every flow agents checked, ran or tested, in its latest version" })));
        this.list = h("div.calls", { tabindex: 0, role: "listbox", "aria-label": "What agents did", onkeydown: (e) => this.key(e) });
        this.detail = h("div.col.detail");
        this.panes = {
            ask: new AskPane(this),
            each: new EachPane(this),
            flow: new FlowPane(this),
        };
        this.el = h("div.view.agent",
            h("div.col.feed", h("div.row", this.modes, h("span.grow"), this.followBtn, this.clearBtn), this.note, this.list),
            this.detail);
        this.pending = null;
        this.render();
        if (app.info.activity) this.connect();
    }

    visible() {
        return this.el.offsetParent !== null;
    }

    shown() {
        this.onnews(null);
        this.render();
    }

    /* connect follows the feed for as long as the page is open, over and
     * over: a proxy, a time limit or a server started again ends a
     * stream, and the next begins with everything there is. */
    async connect() {
        let wait = 500;
        for (;;) {
            const ctl = new AbortController();
            let timer = null;
            const alive = () => {
                clearTimeout(timer);
                timer = setTimeout(() => ctl.abort(), SILENT);
            };
            try {
                alive();
                const resp = await call("activity", { raw: true, signal: ctl.signal });
                for await (const line of lines(resp, readLine)) {
                    alive();
                    wait = 500;
                    this.take(line);
                }
            } catch (e) {
                if (e instanceof APIError && e.status === 403) {
                    this.state = "off";
                    this.why = e.message;
                    clearTimeout(timer);
                    this.render();
                    return;
                }
            }
            clearTimeout(timer);
            this.state = "lost";
            this.soon();
            await new Promise((r) => setTimeout(r, wait));
            wait = Math.min(wait * 2, 5000);
        }
    }

    take(line) {
        const came = !!line.snapshot && this.state === "lost";
        const before = this.feed.calls.length;
        const began = this.feed.apply(line);
        this.state = "live";
        if (line.snapshot) {
            this.missed = came ? this.feed.missed : 0;
            if (this.follow || !this.feed.call(this.sel)) this.sel = this.feed.calls.at(-1)?.id || "";
            if (!this.feed.call(this.sel)) this.behind = 0;
            if (this.missed && !this.follow) this.behind += this.missed;
            for (const k of this.files.keys()) if (!this.feed.call(k.split("/")[0])) this.files.delete(k);
            if (this.missed) this.news(this.feed.calls.at(-1));
            if (before && !this.feed.calls.length) this.setFollow(true);
        }
        if (began) {
            this.missed = 0;
            if (this.follow) this.sel = began.id;
            else this.behind++;
            this.news(began);
        }
        if (line.update?.end) this.news(this.feed.call(line.update.call), true);
        if (began?.flows.length || (line.snapshot && came)) app.views.flows?.agentChanged(this.feed.flows());
        if (line.snapshot || line.update) this.soon();
    }

    /* news tells the other tabs, without leaving them. */
    news(c, ended = false) {
        if (c && !this.visible()) this.onnews(c, ended);
    }

    /* soon draws, at most every so often: an agent's answers can come many
     * a second. */
    soon() {
        if (this.pending) return;
        this.pending = setTimeout(() => {
            this.pending = null;
            if (this.visible()) this.render();
        }, 80);
    }

    setFollow(on) {
        this.follow = on;
        if (on) {
            this.behind = 0;
            if (this.mode === "flows") this.mode = "calls";
            this.sel = this.feed.calls.at(-1)?.id || "";
        }
        this.render();
    }

    setMode(m) {
        this.mode = m;
        if (m === "flows" && !this.feed.flows().some((u) => u.key === this.selFlow)) this.selFlow = this.feed.flows()[0]?.key || "";
        this.render();
    }

    /* pick selects a call; an older one than the newest stops following. */
    pick(id) {
        this.mode = "calls";
        this.sel = id;
        if (id !== this.feed.calls.at(-1)?.id) this.follow = false;
        this.render();
    }

    async clear() {
        try {
            await call("activity/clear", { body: {} });
        } catch (e) {
            warn(`clear: ${e.message}`);
        }
    }

    /* rows are the ids listed, top to bottom. */
    rows() {
        return this.mode === "flows" ? this.feed.flows().map((u) => u.key) : this.groups().flatMap((g) => g.calls.map((c) => c.id));
    }

    /* groups are the sessions, the one that asked last first, with their
     * calls, newest first. */
    groups() {
        const by = new Map();
        for (const c of [...this.feed.calls].reverse()) {
            if (!by.has(c.session.id)) by.set(c.session.id, []);
            by.get(c.session.id).push(c);
        }
        const out = [...by].map(([id, calls]) => ({ session: this.feed.sessions.find((s) => s.id === id) || { ...calls[0].session, connected: false }, calls }));
        for (const s of this.feed.connected()) if (!by.has(s.id)) out.unshift({ session: s, calls: [] });
        return out;
    }

    key(e) {
        const rows = this.rows();
        const at = rows.indexOf(this.mode === "flows" ? this.selFlow : this.sel);
        const go = (i) => {
            const id = rows[Math.max(0, Math.min(rows.length - 1, i))];
            if (id === undefined) return;
            if (this.mode === "flows") {
                this.selFlow = id;
                this.render();
            } else this.pick(id);
        };
        if (e.ctrlKey || e.metaKey || e.altKey) return;
        if (e.key === "ArrowDown") go(at + 1);
        else if (e.key === "ArrowUp") go(at - 1);
        else if (e.key === "Home") go(0);
        else if (e.key === "End") this.setFollow(true);
        else return;
        e.preventDefault();
    }

    render() {
        const live = this.state !== "off";
        for (const b of this.modes.children) b.classList.toggle("on", b.dataset.mode === this.mode);
        this.followBtn.textContent = this.follow ? "Following" : this.behind ? `${this.behind} new · Follow` : "Follow";
        this.followBtn.classList.toggle("on", this.follow);
        this.followBtn.setAttribute("aria-pressed", String(this.follow));
        this.followBtn.disabled = !live;
        this.clearBtn.disabled = !this.feed.calls.some(over);
        this.note.textContent = this.noteText();
        this.note.className = this.state === "lost" ? "note warn" : "note";
        const top = this.list.scrollTop;
        if (this.mode === "flows") this.renderFlows();
        else this.renderCalls();
        this.list.scrollTop = this.follow && this.mode === "calls" ? 0 : top;
        this.list.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: "nearest" });
        this.renderDetail();
    }

    noteText() {
        if (this.state === "off") return "";
        if (this.state === "lost") return "Reconnecting… what is listed stays, and what comes meanwhile will be added.";
        if (this.state === "connecting") return "Connecting…";
        const bits = [];
        const who = [...new Set(this.feed.connected().map((s) => s.agent))];
        if (who.length) bits.push(`Connected: ${who.join(", ")}`);
        if (this.missed) bits.push(`${plural(this.missed, "call")} came while the page was not connected`);
        if (this.feed.dropped) bits.push(`${plural(this.feed.dropped, "older call")} let go to make room`);
        return bits.join(" · ");
    }

    renderCalls() {
        const groups = this.groups();
        fill(this.list, groups.map(({ session: s, calls }) => h("div.group", { role: "group" },
            h("div.session", { title: s.connected ? "connected" : "its session has ended" },
                h("span.dot", { class: s.connected ? "live" : "" }), h("strong", s.agent), s.folder ? h("span.muted", s.folder) : null, s.connected ? null : h("span.muted.small", "ended")),
            calls.length ? null : h("div.muted.small.quiet", "Connected; it has asked nothing yet."),
            calls.map((c) => {
                const o = outcome(c);
                return h("div.call", { class: `${o} ${c.id === this.sel ? "on" : ""}`, role: "option", "aria-selected": String(c.id === this.sel), onclick: () => this.pick(c.id) },
                    h("span.mark", { title: o }, MARKS[o]),
                    h("span.what", title(c)),
                    h("span.muted.small.time", new Date(c.started).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })),
                    h("span.small.tail", tail(c)));
            }))));
    }

    renderFlows() {
        const us = this.feed.flows();
        fill(this.list, us.length ? null : h("div.muted.quiet", "Flows an agent checks, runs or tests are listed here."), us.map((u) => {
            const ok = runs(u.doc);
            const last = u.ran ? `last ended ${u.ran.item.ending || u.ran.item.state}` : "never run";
            return h("div.call", { class: `${ok ? "" : "failed"} ${u.key === this.selFlow ? "on" : ""}`, role: "option", "aria-selected": String(u.key === this.selFlow), onclick: () => {
                this.selFlow = u.key;
                this.render();
            } },
            h("span.mark", { title: ok ? "runs" : "would not run" }, ok ? "✓" : "✗"),
            h("span.what", u.doc.name),
            h("span.muted.small.time", new Date(u.call.started).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })),
            h("span.small.tail", [ok ? last : "would not run", u.doc.saved ? "" : "not saved to a file"].filter(Boolean).join(" · ")));
        }));
    }

    renderDetail() {
        if (this.state === "off") return this.show(this.offPage(), "off");
        let c = this.feed.call(this.sel);
        let place = null;
        if (this.mode === "flows") {
            const u = this.feed.flows().find((x) => x.key === this.selFlow);
            c = u?.call || null;
            place = u ? u.index : null;
        }
        if (!c) return this.show(this.emptyPage(), `empty ${this.feed.connected().map((s) => s.agent)} ${this.mode}`);
        const pane = c.flows.length ? this.panes.flow : c.tool === "ask_each" && c.items.length ? this.panes.each : this.panes.ask;
        if (this.page !== pane) {
            this.page = pane;
            fill(this.detail, pane.el);
        }
        pane.update(c, place);
    }

    show(el, name) {
        if (this.page === name) return;
        this.page = name;
        fill(this.detail, el);
    }

    offPage() {
        if (app.info.public) return h("div.first", h("h2", "Watching agents work"), h("p", "This server is open to anyone, so it does not show what agents ask of it. The window (dcide gui) shows the agents on its own machine."));
        return h("div.first", h("h2", "Watch your agent work"),
            h("p", "This tab can show what an AI agent asks dcide, as it asks: its questions, what they are about, and the answers. It is off, since whoever may use this page would see all of it."),
            h("p", "To turn it on, load the model with --http-activity:"),
            command(`dcide unload`), command(`dcide load --http ${location.host || "127.0.0.1:8080"} --http-activity`),
            h("p.muted", "The window (dcide gui) has the same tab, and needs no setting."));
    }

    emptyPage() {
        const who = [...new Set(this.feed.connected().map((s) => s.agent))];
        if (this.mode === "flows") return h("div.first", h("h2", "No flows yet"), h("p", "Ask your agent to make one: “Write a dcide flow that decides whether a receipt can be approved, and test it on receipts/.” Every version it checks shows here, for you to run, change and keep."));
        if (who.length) return h("div.first", h("h2", `Connected: ${who.join(", ")}`), h("p", "Its first question will show here as it asks it. If the model is not loaded yet, that one takes a while: this tab says what it is waiting for."), example());
        return h("div.first", h("h2", "Watch your agent work"),
            h("p", "Give your agent dcide's tools once, in a terminal, then start it again:"),
            command("dcide mcp install claude"), command("dcide mcp install opencode"),
            example(),
            h("p.muted", "What it asks shows here as it asks it, and everything it makes is yours to run again, change and keep."));
    }

    /* file is a call's input i, as a File. */
    file(c, i) {
        const k = `${c.id}/${i}`;
        const inp = c.inputs[i];
        if (!this.files.has(k)) {
            const p = (async () => {
                if (!inp.held) throw new Error(inp.lost ? `${inp.name} was ${inp.lost}` : `${inp.name} is not a file`);
                const resp = await call(`activity/${encodeURIComponent(c.id)}/${i}`, { raw: true });
                const name = (inp.name || "input").split(/[\\/]/).pop();
                return new File([await resp.blob()], name, { type: (resp.headers.get("X-Dcide-Type") || "").split(";")[0] });
            })();
            p.catch(() => this.files.delete(k));
            this.files.set(k, p);
            while (this.files.size > KEEP_FILES) this.files.delete(this.files.keys().next().value);
        }
        return this.files.get(k);
    }

    /* picture is the one picture among a call's inputs at places, or null:
     * boxes are drawn on it. */
    async picture(c, places) {
        const pics = (places || []).filter((i) => isPicture(c.inputs[i]));
        if (pics.length !== 1) return null;
        try {
            return await this.file(c, pics[0]);
        } catch {
            return null;
        }
    }

    /* read is the text a call's answers point into, "" when it is not a
     * plain text. */
    async read(c, places) {
        if (places?.length !== 1) return "";
        const inp = c.inputs[places[0]];
        if (inp.kind === "json") return "";
        if (!inp.held) return inp.text || "";
        if (inp.kind !== "text" && !/\.(txt|md|log)$/i.test(inp.name)) return "";
        try {
            return await (await this.file(c, places[0])).text();
        } catch {
            return "";
        }
    }

    /* records are a call's inputs at places, as this browser keeps inputs,
     * its files fetched. */
    async records(c, places) {
        const out = [], gone = [];
        for (const i of places || []) {
            const inp = c.inputs[i];
            if (!inp.held && !inp.lost) {
                out.push({ name: inp.name || "text", text: inp.text ?? "", kind: inp.kind });
                continue;
            }
            try {
                const f = await this.file(c, i);
                out.push({ name: inp.name || f.name, path: f.name, kind: inp.kind, blob: await putBlob(f, f.name) });
            } catch {
                gone.push(inp.name);
            }
        }
        if (gone.length) warn(`no longer to be had from the server: ${gone.join(", ")}`);
        return { records: out, gone };
    }

    /* openAsk opens a call's questions in the Ask tab, over the inputs of
     * its item, or of all of them. */
    async openAsk(c, it) {
        status("Bringing the agent's question…");
        let records;
        if (it) ({ records } = await this.records(c, it.inputs));
        else {
            // Each item was asked about on its own, which the Ask tab does
            // with files: a text becomes one. What was read with every
            // item comes after them.
            const n = c.items.length;
            records = (await this.records(c, c.items.map((_, i) => i))).records;
            for (const r of records) {
                if (r.blob) continue;
                const name = `${r.name || "text"}.${r.kind === "json" ? "json" : "txt"}`;
                r.blob = await putBlob(new File([r.text], name, { type: "text/plain" }), name);
                r.name = r.path = name;
                delete r.text;
            }
            records.push(...(await this.records(c, c.inputs.map((_, i) => i).slice(n))).records);
        }
        const step = it?.answers ? [{ node: "ask", kind: "ask", answers: it.answers, tokens: it.tokens, seconds: it.seconds }] : [];
        await app.views.ask.showRun({ id: `of ${c.session.agent}`, kind: "ask", model: c.model, inputs: records, steps: step, flow: { name: "ask", nodes: [{ id: "ask", kind: "ask", questions: c.questions }] } });
        if (!it) app.views.ask.inputs.setTogether(false);
        status(`Opened what ${c.session.agent} asked: change it and ask again`);
    }

    /* openFlow opens the flow at place i of a call in the Flows tab, with
     * the inputs of item it (or of its last run), its sub-flows, its tests
     * and that run. then is "run" to run it again, or "inputs" to swap
     * what it runs on. */
    async openFlow(c, i, it, then = "") {
        const doc = c.flows[i];
        if (!doc.flow) return;
        const use = this.feed.flows().find((u) => u.key === flowKey(c, i));
        let from = c;
        if (!it && use?.ran) [from, it] = [use.ran.call, use.ran.item];
        status(`Bringing ${doc.name}…`);
        const { records, gone } = await this.records(from, it?.inputs);
        const cases = [];
        if (use?.tested) for (const x of use.tested.call.items) if ((x.flow || 0) === use.tested.index) cases.push({ name: x.name, expect: x.expect, inputs: (await this.records(use.tested.call, x.inputs)).records });
        const run = it && over(it) ? { ...this.run(from, it), inputs: records } : null;
        const v = app.views.flows;
        if (!(await v.openAgent({ key: flowKey(c, i), doc, agent: c.session.agent, records, cases, run: then ? null : run }, this.force))) return status("");
        app.select("Flows");
        if (then === "run") {
            if (!it) return this.swap(v, "Pick what to run it on: the agent has not run it");
            if (gone.length) return this.swap(v, "Some of the agent's inputs are gone: add others");
            await v.runScript(null, records, "");
        } else if (then === "inputs") this.swap(v, "Swap the inputs, then ▶ Run");
    }

    /* reopen opens a flow's latest version in place of the one the Flows
     * tab has. */
    async reopen(use) {
        this.force = true;
        try {
            await this.openFlow(use.call, use.index, null);
        } finally {
            this.force = false;
        }
    }

    swap(v, text) {
        v.showPane("Inputs");
        status(text);
    }

    /* run is an item's run as the history keeps one. */
    run(c, it) {
        const doc = c.flows[it.flow || 0];
        return {
            id: it.run || c.id, kind: "flow", name: doc.name, flow: doc.flow, model: c.model, started: c.started, seconds: it.seconds, steps: it.steps || [], ending: it.ending, error: it.error,
            stopped: it.state === "cancelled" || undefined, test: c.tool === "flow_test" ? it.name : undefined,
            inputs: (it.inputs || []).map((i) => ({ name: c.inputs[i].name, text: c.inputs[i].text, kind: c.inputs[i].kind, at: i })),
        };
    }
}

function command(text) {
    return h("div.row.command", h("code", text), button("Copy", async () => (await copy(text)) && status(`Copied: ${text}`), { class: "small" }));
}

function example() {
    return h("div", h("p", "Then ask it for something like:"), command("Use dcide to find which of the pictures in photos/ show a receipt, and read each one's total."));
}

/* Head is the top of every pane: what the call is, who asked, when, and
 * what may be done with it. */
class Head {
    constructor() {
        this.title = h("h2");
        this.meta = h("div.muted.small");
        this.stage = h("div.stage");
        this.error = h("div.note.error");
        this.btns = h("div.row.wrap");
        this.el = h("div.head", h("div.row.wrap", this.title, h("span.grow"), this.btns), this.meta, this.stage, this.error);
    }

    update(c) {
        this.title.textContent = title(c);
        const t = c.seconds ? ` · ${Number(c.seconds).toFixed(1)} s` : "";
        this.meta.textContent = `${c.session.agent}${c.session.folder ? ` in ${c.session.folder}` : ""} · ${when(c.started)}${t}${c.model ? ` · ${c.model}` : ""} · ${c.state}`;
        this.stage.textContent = c.stage ? `${c.stage[0].toUpperCase()}${c.stage.slice(1)}…` : "";
        this.stage.hidden = !c.stage;
        this.error.textContent = c.error || "";
        this.error.hidden = !c.error;
    }
}

/* asked lists questions before they are answered. */
function asked(c) {
    if (!(c.questions instanceof Map)) return null;
    return [...c.questions].map(([name, q]) => {
        const cr = q instanceof Map ? q.get("criteria") : null;
        const options = Array.isArray(cr) ? cr : cr instanceof Map ? [...cr.keys()] : [];
        return h("div.card.acard", h("h4", name, " ", h("span.muted.small", q.get?.("type") || "")), h("div.muted", q.get?.("instructions") || ""), options.length ? h("div.small", options.join(" · ")) : null);
    });
}

/* Answer draws one item's answers, or what is asked while there are none:
 * only when they changed, so what is read is not drawn over. */
class Answer {
    constructor(view) {
        this.v = view;
        this.pic = new Picture();
        this.results = new Results({ empty: "" });
        this.el = this.results.el;
    }

    async show(c, it) {
        if (this.item === it && this.id === c.id && this.over === over(c)) return;
        Object.assign(this, { item: it, id: c.id, over: over(c) });
        const same = () => this.item === it && this.id === c.id;
        const file = await this.v.picture(c, it?.inputs);
        const text = it?.answers ? await this.v.read(c, it.inputs) : "";
        if (!same()) return;
        const picture = file ? this.pic.show(file) : null;
        if (it?.answers) {
            const res = resultOf(c, it, scalar);
            res.state_text = text;
            this.results.show(res, c.questions, { title: it.name || "", threshold: app.prefs.threshold ?? 0.5, picture });
            return;
        }
        this.results.clear();
        const about = (it?.inputs || []).map((i) => c.inputs[i]).filter((x) => x.text);
        fill(this.results.visual,
            it?.error ? h("div.empty.error", it.error) : null,
            picture?.el, asked(c), about.map((x) => [h("h4.muted", x.name), h("pre.source", x.text)]),
            (it?.inputs || []).length && !about.length && !picture ? h("div.muted.small", `Of: ${it.inputs.map((i) => c.inputs[i].name).join(", ")}`) : null);
        this.results.meta.textContent = it?.state === "running" ? "Asking…" : it?.state === "waiting" ? "Not reached yet" : "";
    }
}

class AskPane {
    constructor(view) {
        this.head = new Head();
        this.answer = new Answer(view);
        this.open = button("Open in Ask", () => view.openAsk(this.c, this.c.items[0]).catch((e) => error(e.message)), { class: "accent", title: "these questions and inputs in the Ask tab, to change and ask again" });
        this.head.btns.append(this.open);
        this.el = h("div.pane", this.head.el, this.answer.el);
    }

    update(c) {
        this.c = c;
        this.head.update(c);
        this.open.disabled = !c.items.length;
        this.answer.show(c, c.items[0]);
    }
}

class EachPane {
    constructor(view) {
        this.v = view;
        this.head = new Head();
        this.answer = new Answer(view);
        this.bar = h("progress", { max: 1 });
        this.count = h("span.small.muted");
        this.filterBox = h("span");
        this.table = h("table.rows");
        this.wrap = h("div.tablewrap", { tabindex: 0, onkeydown: (e) => this.key(e) }, this.table);
        const go = (it) => () => view.openAsk(this.c, it()).catch((e) => error(e.message));
        this.one = button("Open this one in Ask", go(() => this.c.items[this.sel]), { title: "these questions about the row selected, in the Ask tab" });
        this.head.btns.append(this.one, button("Open all in Ask", go(() => null), { class: "accent", title: "these questions about every input, in the Ask tab, to change and ask again" }));
        this.el = h("div.pane", this.head.el, h("div.row.wrap", this.bar, this.count, h("span.grow"), this.filterBox), h("div.split", this.wrap, this.answer.el));
    }

    update(c) {
        if (this.c?.id !== c.id) {
            this.filter = "";
            this.sel = 0;
            this.chosen = false;
            this.drawn = [];
            this.names = c.questions instanceof Map ? [...c.questions.keys()] : [];
            const f = filters(c);
            fill(this.filterBox, h("label.inline", "Show ", select(f, "", { onchange: (e) => {
                this.filter = e.target.value;
                // What is selected is among what is shown.
                const fits = (it) => matches(it, this.filter, app.prefs.threshold ?? 0.5);
                if (!fits(this.c.items[this.sel])) {
                    const at = this.c.items.findIndex(fits);
                    if (at >= 0) [this.sel, this.chosen] = [at, true];
                }
                this.drawRows(true);
            } })));
            this.body = h("tbody");
            fill(this.table, h("thead", h("tr", h("th", ""), h("th", "input"), this.names.map((n) => h("th", n)))), this.body);
        }
        this.c = c;
        this.head.update(c);
        const n = c.items.filter(over).length;
        this.bar.value = c.items.length ? n / c.items.length : 0;
        this.bar.hidden = over(c);
        // The last answered is shown until a row is picked.
        if (!this.chosen && !over(c)) {
            const last = c.items.findLastIndex((it, i) => over(it) && it !== this.drawn[i]);
            if (last >= 0) this.sel = last;
        }
        this.drawRows();
    }

    drawRows(all = false) {
        const c = this.c;
        let shown = 0;
        c.items.forEach((it, i) => {
            const tr = this.body.children[i];
            const fits = matches(it, this.filter, app.prefs.threshold ?? 0.5);
            if (fits) shown++;
            if (tr && !all && this.drawn[i] === it) {
                tr.classList.toggle("on", i === this.sel);
                return;
            }
            const row = h("tr", { class: `${it.state === "failed" ? "failed" : it.state === "done" ? "" : "dim"} ${i === this.sel ? "on" : ""}`, hidden: !fits, onclick: () => this.pick(i) },
                h("td", MARKS[it.state]), h("td.item", { title: it.name }, it.name || String(i + 1)),
                it.error ? h("td", { colspan: Math.max(1, this.names.length) }, it.error) : this.names.map((q) => h("td", it.answers?.[q] ? scalar(it.answers[q]) : "")));
            row.hidden = !fits;
            if (tr) tr.replaceWith(row);
            else this.body.append(row);
            this.drawn[i] = it;
        });
        const n = c.items.filter(over).length;
        const failed = c.items.filter((it) => it.state === "failed").length;
        this.count.textContent = `${n} of ${c.items.length} done${failed ? ` · ${failed} failed` : ""}${this.filter ? ` · ${shown} shown` : ""}`;
        this.answer.show(c, c.items[this.sel]);
    }

    pick(i) {
        this.sel = i;
        this.chosen = true;
        this.drawRows();
        this.body.children[i]?.scrollIntoView({ block: "nearest" });
    }

    key(e) {
        const d = e.key === "ArrowDown" ? 1 : e.key === "ArrowUp" ? -1 : 0;
        if (!d) return;
        e.preventDefault();
        for (let i = this.sel + d; i >= 0 && i < this.c.items.length; i += d) if (!this.body.children[i].hidden) return this.pick(i);
    }
}

/* FlowPane shows the flows of a check, a run or a test: the graph, with
 * what is wrong or the path taken, and under it the cases and the steps. */
class FlowPane {
    constructor(view) {
        this.v = view;
        this.head = new Head();
        this.resultPicture = new Picture();
        this.graph = new Graph({ geometry: app.info.node, readonly: true, onselect: (id) => this.pickNode(id) });
        this.steps = new RunPane(this, { watch: true });
        this.flowBox = h("span");
        this.saved = h("span.chip");
        this.issues = h("div.issues");
        this.cases = h("table.rows");
        this.casesWrap = h("div.tablewrap.cases", this.cases);
        const act = (f) => () => f().catch((e) => error(e.message));
        this.btns = [
            button("▶ Run again", act(() => view.openFlow(this.c, this.at, this.item(), "run")), { class: "accent", title: "run this flow on the same inputs, as your own run, in the Flows tab" }),
            button("Run on other inputs…", act(() => view.openFlow(this.c, this.at, this.item(), "inputs")), { title: "open it in the Flows tab with its inputs, to swap them before running" }),
            button("Open in Flows", act(() => view.openFlow(this.c, this.at, this.item())), { title: "the whole editor, with this flow, its inputs, its sub-flows, its tests and this run: change it, fork the run, save it" }),
            button("Copy flow JSON", () => copy(fileText(this.doc().flow)).then((ok) => ok && status("Copied the flow: paste it to the agent, or save it as NAME.flow.json")), { title: "the flow as NAME.flow.json has it" }),
            button("Download", () => {
                download(`${this.doc().name}.flow.json`, fileText(this.doc().flow), "application/json");
                info("put the file where the agent works, so it can run your version");
            }, { title: "save it as NAME.flow.json" }),
        ];
        this.head.btns.append(...this.btns);
        this.el = h("div.pane.flowpane", this.head.el, h("div.row.wrap", this.flowBox, this.saved, h("span.grow"), button("Fit", () => this.graph.fit(), { class: "small" })), this.issues, this.graph.el, this.casesWrap, this.steps.el);
        new ResizeObserver(() => this.unfit && this.fit()).observe(this.graph.el);
    }

    doc() {
        return this.c.flows[this.at];
    }

    item() {
        return this.c.items[this.sel] || null;
    }

    blobOf(i) {
        return i.at === undefined ? null : this.v.file(this.c, i.at).catch(() => null);
    }

    update(c, place) {
        const fresh = this.c?.id !== c.id || (place !== null && place !== this.at);
        if (fresh) {
            this.at = place ?? 0;
            this.chosen = false;
            this.sel = -1;
            this.shownItem = undefined;
        }
        const moved = fresh;
        this.c = c;
        this.head.update(c);
        this.pickItem();
        if (moved) this.drawFlow();
        this.drawCases();
        this.drawRun();
    }

    /* pickItem chooses the run shown: the one going on, until one is
     * picked. */
    pickItem() {
        const mine = this.c.items.map((it, i) => [it, i]).filter(([it]) => (it.flow || 0) === this.at);
        if (this.chosen && this.sel >= 0) return;
        if (over(this.c) && this.sel >= 0) return;
        const going = mine.find(([it]) => it.state === "running") || mine.findLast(([it]) => over(it)) || mine[0];
        this.sel = going ? going[1] : -1;
    }

    setFlow(i) {
        this.at = i;
        this.chosen = false;
        this.sel = -1;
        this.shownItem = undefined;
        this.pickItem();
        this.drawFlow();
        this.drawCases();
        this.drawRun();
    }

    drawFlow() {
        const c = this.c, d = this.doc();
        fill(this.flowBox, c.flows.length > 1 ? h("label.inline", "Flow ", select(c.flows.map((f, i) => [String(i), `${f.name}${runs(f) ? "" : " ✗"}`]), String(this.at), { onchange: (e) => this.setFlow(Number(e.target.value)) })) : h("strong", d.name));
        this.saved.textContent = d.saved ? "in the agent's files" : "not saved to a file";
        this.saved.title = d.saved ? "the agent runs it from a file of its own" : "the agent gave this flow whole: it goes when the model is unloaded, unless one of you saves it";
        this.saved.hidden = !d.flow;
        fill(this.issues, d.error ? h("div.error", d.error) : null, d.issues.map((i) => button(`${i.node ? `${i.node}: ` : ""}${i.message}`, () => this.pickNode(i.node || ""), { class: `issue ${i.warning ? "warn" : "error"}` })));
        this.graph.issues = new Map();
        for (const i of d.issues) if (i.node && (!i.warning || !this.graph.issues.has(i.node))) this.graph.issues.set(i.node, i.warning ? "warning" : "error");
        this.graph.selected = "";
        this.graph.lit = [];
        this.graph.litProb = new Map();
        this.graph.running = "";
        this.graph.el.hidden = !d.flow;
        for (const b of this.btns) b.disabled = !d.flow;
        this.btns[0].disabled = !runs(d);
        this.graph.draw(d.flow);
        this.unfit = true;
        requestAnimationFrame(() => this.fit());
    }

    fit() {
        if (!this.graph.svg.getBoundingClientRect().width) return;
        this.graph.fit();
        this.unfit = false;
    }

    pickNode(id) {
        this.graph.selected = id;
        this.graph.draw();
        const at = (this.item()?.steps || []).findLastIndex((s) => s.node === id);
        if (at >= 0) this.steps.showStep(at);
    }

    drawCases() {
        const test = this.c.tool === "flow_test";
        this.casesWrap.hidden = !test;
        if (!test) return;
        fill(this.cases, h("thead", h("tr", ["", "case", "of", "should end", "ended"].map((t) => h("th", t)))),
            h("tbody", this.c.items.map((it, i) => ((it.flow || 0) !== this.at ? null : h("tr", { class: `${i === this.sel ? "on" : ""} ${over(it) ? (it.pass ? "pass" : "failed") : "dim"}`, onclick: () => {
                this.sel = i;
                this.chosen = true;
                this.drawCases();
                this.drawRun();
            } }, h("td", over(it) ? (it.pass ? "✓" : "✗") : MARKS[it.state]), h("td", it.name), h("td", (it.inputs || []).map((x) => this.c.inputs[x].name).join(", ")), h("td", it.expect), h("td", it.error || it.ending || it.state))))));
    }

    /* drawRun shows the run's steps as they come, adding to those drawn,
     * and its path on the graph. */
    drawRun() {
        const it = this.item();
        this.steps.el.hidden = !it;
        if (!it) return;
        if (this.shownItem === it) return;
        const run = this.v.run(this.c, it);
        const grew = this.shownItem && this.shownSel === this.sel && !over(this.shownItem);
        this.shownItem = it;
        this.shownSel = this.sel;
        this.flow = this.doc().flow;
        this.lastInputs = run.inputs;
        if (over(it)) {
            this.steps.show(run);
            return this.light(run, 0); // all of its path, not only up to the step shown
        }
        if (!grew) this.steps.start(run.inputs);
        const have = this.steps.steps.length;
        for (const s of run.steps.slice(have)) this.steps.addStep(s);
        this.light(run, 0);
        this.graph.running = run.steps.length ? run.steps.at(-1).next || "" : this.flow?.start || "";
        this.graph.draw();
        const ask = run.steps.findLastIndex((s) => s.kind === "ask");
        if (ask >= have) this.steps.showStep(ask);
    }

    light(run, upto) {
        const steps = upto > 0 ? run.steps.slice(0, upto) : run.steps;
        this.graph.lit = steps.map((s) => s.node);
        this.graph.litProb = new Map(steps.filter((s) => s.prob != null && s.next).map((s) => [`${s.node}>${s.next}`, s.prob]));
        this.graph.running = "";
        this.graph.draw();
    }
}
