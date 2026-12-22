/* The Ask tab: inputs on the left, questions in the middle, the answer on
 * the right. The same as dcide -s SCHEMA FILE. */

import { APIError, askStream, call, withMedia } from "./api.js";
import { Results } from "./answers.js";
import { app, error, info, setHuman, status, warn } from "./app.js";
import { button, copy, download, field, h, select } from "./dom.js";
import { answerDialog, scalar } from "./human.js";
import { Inputs, Picture } from "./inputs.js";
import { parse, stringify, toPlain } from "./ojson.js";
import { ProgressBar } from "./progress.js";
import { Builder } from "./questions.js";
import { keepRun } from "./store.js";
import { normFlow } from "./flows/model.js";

export class AskView {
    constructor() {
        this.inputs = new Inputs({ onchange: () => this.checkReady(), onselect: (i) => this.showFile(i) });
        this.builder = new Builder({ onchange: () => this.checkReady() });
        this.setSize = h("input.small", { type: "number", min: 1, max: 64, placeholder: "16", title: "--set-size: questions read together in one pass (empty: 16, as trained)" });
        this.readout = select(["median", "mean", "argmax"], "median", { title: "--score-readout: how a score reads its level" });
        this.abstain = h("input.small", { type: "text", title: "--abstain-below: pick a choice's \"I don't know\" option below this confidence (empty: never)" });
        this.threshold = h("input.small", { type: "text", value: String(app.prefs.threshold ?? 0.5), title: "--threshold: the probability of yes that counts as yes, for the verdict shown" });
        this.uncal = h("input", { type: "checkbox" });
        this.runBtn = button("Ask  (Ctrl+Enter)", () => this.run(), { class: "accent" });
        this.cancelBtn = button("Cancel", () => this.cancel(), { disabled: true });
        this.bar = new ProgressBar();
        this.why = h("div.note");
        this.results = new Results({
            empty: "Answers appear here.\n\nTry Examples ▸ Support ticket, then Ctrl+Enter.",
            buttons: [
                button("Copy JSON", async () => (await this.results.copyJSON()) && status("Copied")),
                button("Copy answers", async () => (await this.results.copyLines()) && status("Copied")),
                button("Save…", () => this.saveResult(), { title: "Save the answer as JSON (Ctrl+S)" }),
                button("Copy as command", () => this.copyCommand(), { title: "The dcide command that asks the same (Ctrl+Shift+C)" }),
                button("Copy as curl", () => this.copyCurl(), { title: "The questions and inputs as a request to this server's System One API (POST /v1/systemone)" }),
            ],
        });
        this.resultPicture = new Picture();
        const examples = select([["", "Examples ▸"], ...app.info.ask_examples.map((e, i) => [String(i), e.title])], "", {
            class: "menu examples",
            onchange: (e) => {
                const i = e.target.value;
                e.target.value = "";
                if (i !== "") this.loadExample(app.info.ask_examples[Number(i)]);
            },
        });
        const adv = h(
            "details.advanced",
            h("summary", "Advanced"),
            h("div.grid2",
                field("Questions a pass", this.setSize),
                field("Score reads", this.readout),
                field("Abstain below", this.abstain),
                field("Yes from", this.threshold),
            ),
            h("label.inline", this.uncal, " Uncalibrated: the model's raw probabilities"),
        );
        this.humanBox = h("input", { type: "checkbox", title: "Answer the questions yourself, in a dialog, instead of the model", onchange: (e) => setHuman(e.target.checked) });
        app.onHuman.add((on) => (this.humanBox.checked = on));
        const mid = h(
            "div.col.mid",
            h("div.row", examples, h("span.grow"), h("label.inline", this.humanBox, " I answer")),
            this.builder.el,
            adv,
            h("div.row", this.runBtn, this.cancelBtn, h("span.grow"), button("Make a flow", () => this.makeFlow(), { title: "Branch on the answers: these questions and inputs as a flow, in the Flows tab, to add what happens after each answer" })),
            this.bar.el,
            this.why,
        );
        this.el = h("div.view.ask", h("div.col.left", this.inputs.el), mid, h("div.col.right", this.results.el));
        this.perFile = null;
        this.checkReady();
    }

    checkReady() {
        let msg = this.inputs.check() || this.builder.problem();
        this.why.textContent = msg && !this.ctl ? msg : this.ctl ? this.why.textContent : "";
        this.why.className = msg && !this.ctl ? "note error" : "note";
        return msg;
    }

    options() {
        const o = {};
        const t = this.setSize.value.trim();
        if (t) {
            o.set_size = Number(t);
            if (!(o.set_size > 0 && Number.isInteger(o.set_size))) throw new Error(`questions a pass is a positive whole number, not "${t}"`);
        }
        if (this.uncal.checked) o.uncalibrated = true;
        if (this.readout.value !== "median") o.score_readout = this.readout.value;
        const a = this.abstain.value.trim();
        if (a) {
            o.abstain_below = Number(a);
            if (!Number.isFinite(o.abstain_below)) throw new Error(`abstain below is a number, not "${a}"`);
        }
        return o;
    }

    thresholdValue() {
        const v = Number(this.threshold.value);
        return Number.isFinite(v) ? v : 0.5;
    }

    async run() {
        if (this.ctl) return;
        const problem = this.checkReady();
        if (problem) return;
        let opts, media;
        try {
            opts = this.options();
            media = this.inputs.mediaOptions();
        } catch (e) {
            this.fail(e);
            return;
        }
        const schema = this.builder.schema();
        if (!this.inputs.files.length && !this.inputs.hasText()) return this.fail(new Error("nothing to ask about: add files or type text"));
        this.ctl = new AbortController();
        this.busy(true);
        this.why.textContent = app.human ? "Answer the questions in the dialog…" : "";
        this.why.className = "note";
        const began = Date.now();
        try {
            if (this.inputs.eachMode()) await this.runEach(schema, opts, media, began);
            else {
                const res = await this.askOnce(schema, opts, media, this.inputs.files);
                if (res) {
                    this.last = res;
                    this.perFile = null;
                    this.inputs.clearAnswers();
                    this.showResult(res, "");
                    const run = res.run;
                    if (run) {
                        run.inputs = await this.inputs.record();
                        await keepRun(run);
                        app.views.flows?.history.refresh();
                    }
                    this.why.textContent = "";
                    status(`Answered in ${((Date.now() - began) / 1000).toFixed(1)} s`);
                }
            }
        } catch (e) {
            this.fail(e);
        } finally {
            this.ctl = null;
            this.busy(false);
            app.refreshStatus?.();
        }
    }

    /* askOnce asks about files and the text box. */
    async askOnce(schema, opts, media, files) {
        if (app.human) return this.askHuman(schema, files);
        return withMedia(async (id) => {
            const inputs = await this.inputs.apiInputs(id, files);
            return askStream({ questions: schema, inputs, ...media, options: opts }, this.ctl.signal, (p) => this.bar.show(p));
        });
    }

    async askHuman(schema, files) {
        let about = this.inputs.hasText() ? `── text ──\n${this.inputs.text.value.slice(0, 8000)}` : "";
        for (const f of files) about += `${about ? "\n\n" : ""}${f.name}: a ${f.kind || "file"}`;
        const answers = await answerDialog("Answer the questions", "You answer instead of the model (I answer). The answer is shown as the model's would be.", schema, { about });
        if (!answers) throw new Error("not answered: the question dialog was closed");
        const names = [...answers.keys()];
        const plain = toPlain(answers);
        return { names, answers: plain, input_tokens: 0, seconds: 0, device: "you", lines: names.map((n) => scalar(plain[n])) };
    }

    async runEach(schema, opts, media, began) {
        this.perFile = new Map();
        this.inputs.clearAnswers();
        let failed = 0;
        const files = [...this.inputs.files];
        for (let i = 0; i < files.length; i++) {
            if (this.ctl.signal.aborted) break;
            if (!app.human) this.bar.count(i, files.length, files[i].name);
            this.why.textContent = `Asking about ${files[i].name} (${i + 1} of ${files.length})…`;
            try {
                const res = await this.askOnce(schema, opts, media, [files[i]]);
                this.perFile.set(files[i], res);
                this.inputs.setAnswer(i, (res.lines || []).join(" · "));
                if (res.run) {
                    res.run.inputs = (await this.inputs.record()).filter((x) => x.text !== undefined || x.name === files[i].name);
                    await keepRun(res.run);
                }
            } catch (e) {
                if (this.ctl.signal.aborted) throw e;
                failed++;
                this.perFile.set(files[i], { error: e.message });
                this.inputs.setAnswer(i, "failed");
                error(`${files[i].name}: ${e.message}`);
            }
        }
        app.views.flows?.history.refresh();
        this.why.textContent = `Answered ${files.length - failed} files; select one to see its answer.${failed ? ` ${failed} failed (see the log).` : ""}`;
        status(`Answered ${files.length - failed} files in ${((Date.now() - began) / 1000).toFixed(1)} s`);
        this.showFile(this.inputs.selected >= 0 ? this.inputs.selected : 0);
    }

    showFile(i) {
        if (!this.perFile) return;
        const f = this.inputs.files[i];
        const res = f && this.perFile.get(f);
        if (!res) return;
        if (res.error) {
            this.results.message(`${f.name}: ${res.error}`, true);
            return;
        }
        this.last = res;
        this.showResult(res, f.name, f.kind === "image" ? f : null);
    }

    showResult(res, title, pictureFile) {
        let pic = null;
        const pics = this.inputs.pictures();
        const file = pictureFile || (pics.length === 1 ? pics[0] : null);
        if (file) pic = this.resultPicture.show(file.file);
        const vid = this.inputs.files.find((f) => f.kind === "video");
        this.results.show(res, this.builder.schema(), {
            title,
            threshold: this.thresholdValue(),
            picture: pic,
            onSegment: vid ? (t) => {
                const i = this.inputs.files.indexOf(vid);
                if (this.inputs.selected !== i) this.inputs.selectIndex(i);
                setTimeout(() => this.inputs.video.seekTime(t), 50);
            } : null,
        });
    }

    fail(e) {
        if (e.name === "AbortError" || this.ctl?.signal.aborted) {
            this.why.textContent = "Cancelled.";
            this.why.className = "note";
            return;
        }
        this.why.textContent = e.message;
        this.why.className = "note error";
        if (!(e instanceof APIError && e.body?.input)) error(`ask: ${e.message}`);
        else warn(e.message);
    }

    busy(on) {
        this.runBtn.disabled = on;
        this.cancelBtn.disabled = !on;
        this.el.classList.toggle("busy", on);
        if (on && !app.human) this.bar.start("sending the inputs");
        else this.bar.stop();
    }

    cancel() {
        this.ctl?.abort();
    }

    loadExample(ex) {
        if (ex.state) this.inputs.text.value = ex.state;
        this.builder.setMode("cards");
        this.builder.load(parse(ex.schema));
        this.inputs.changed();
        app.select("Ask");
    }

    saveResult() {
        if (!this.last) return warn("nothing to save yet: ask first");
        download("answer.json", this.results.jsonBox.textContent + "\n", "application/json");
    }

    commandRequest(id) {
        return this.inputs.apiInputs(id).then((inputs) => ({
            questions: this.builder.schema(),
            inputs,
            each: this.inputs.eachMode(),
            ...this.inputs.mediaOptions(),
            options: this.options(),
            url: new URL("..", document.baseURI).toString(),
        }));
    }

    async copyCommand() {
        try {
            const r = await withMedia(async (id) => call("command", { body: await this.commandRequest(id) }));
            await copy(r.command);
            status("Copied the command");
            info(`copied: ${r.command}`);
        } catch (e) {
            error(`copy as command: ${e.message}`);
        }
    }

    async copyCurl() {
        try {
            const r = await withMedia(async (id) => call("command", { body: await this.commandRequest(id) }));
            const cmd = r.curl.join("\n\n");
            await copy(cmd);
            status("Copied the curl command");
            info(`copied:\n${cmd}`);
            for (const n of r.notes || []) warn(`copy as curl: ${n}`);
            if (this.inputs.files.length) warn("copy as curl: the command names each file by its name: run it in the folder that holds them");
        } catch (e) {
            error(`copy as curl: ${e.message}`);
        }
    }

    async makeFlow() {
        try {
            const inputs = await withMedia((id) => this.inputs.apiInputs(id));
            const text = await call("flows/from-questions", { body: { questions: this.builder.schema(), inputs }, raw: true }).then((r) => r.text());
            const f = parse(text);
            const rec = await this.inputs.record();
            f.set("inputs", rec);
            await app.views.flows.openFlow(f, { select: "ask", unsaved: true });
            app.select("Flows");
            status("A flow of the Ask tab's questions: add branches to its Ask node (on the right), then ▶ Run");
        } catch (e) {
            warn(`make a flow: ${e.message}`);
        }
    }

    /* saved is the tab as a .dcide file holds it (session.Saved). */
    saved() {
        const o = this.options();
        const t = this.thresholdValue();
        const options = { ...o };
        if (t !== 0.5) options.threshold = t;
        const si = this.inputs.saved();
        si.files = this.inputs.files.map((f) => f.name);
        return new Map([
            ["dcide", 1],
            ["kind", "ask"],
            ["questions", this.builder.schema()],
            ["options", options],
            ["inputs", si],
        ]);
    }

    async apply(saved, blobs) {
        this.builder.load(saved.get("questions"));
        const o = toPlain(saved.get("options") || new Map());
        this.setSize.value = o.set_size ? String(o.set_size) : "";
        this.uncal.checked = !!o.uncalibrated;
        this.readout.value = o.score_readout || "median";
        this.abstain.value = o.abstain_below != null ? String(o.abstain_below) : "";
        this.threshold.value = String(o.threshold ?? 0.5);
        const si = toPlain(saved.get("inputs") || new Map());
        const missing = await this.inputs.restore((si.files || []).map((p) => {
            const name = p.split(/[\\/]/).pop();
            return { name, path: name, blob: blobs?.[name] };
        }));
        this.inputs.applySaved(si);
        return missing;
    }

    /* showRun shows an ask kept in the history: its questions, inputs and
     * answers. */
    async showRun(run) {
        app.select("Ask");
        const f = normFlow(run.flow || {});
        const n = f.nodes.find((x) => x.kind === "ask");
        if (n?.questions instanceof Map) this.builder.load(n.questions);
        const missing = await this.inputs.restore(run.inputs || []);
        this.inputs.setTogether(true); // one run read them all
        this.inputs.check();
        if (missing.length) warn(`no longer kept in this browser: ${missing.join(", ")}`);
        const st = (run.steps || []).find((x) => x.kind === "ask");
        if (!st) return;
        const names = Object.keys(st.answers || {});
        const res = { names, answers: st.answers || {}, input_tokens: st.tokens || 0, seconds: st.seconds || 0, device: run.model || "", lines: names.map((k) => scalar(st.answers[k])) };
        this.last = res;
        this.perFile = null;
        this.showResult(res, `run ${run.id}`);
    }

    schemaText() {
        return stringify(this.builder.schema(), 1);
    }
}

