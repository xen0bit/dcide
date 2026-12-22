/* The Models tab: the model this server holds and the speech model, and
 * loading another decision model in place - downloaded first if need be,
 * while the page keeps working. */

import { call } from "./api.js";
import { app, error, info, status } from "./app.js";
import { button, copy, field, fill, h, humanBytes, select, when } from "./dom.js";

export class ModelsView {
    constructor() {
        this.statusBox = h("dl.kv");
        this.speechBox = h("dl.kv");
        this.table = h("table.rows.models");
        this.device = select(app.info.devices, "auto");
        this.pick = select([], "");
        this.loadBtn = button("Load", () => this.load(), { class: "accent" });
        this.cancelBtn = button("Cancel loading", () => this.cancelLoad(), { disabled: true });
        this.again = h("div");
        this.fetchBar = h("progress", { max: 1, value: 0, hidden: true });
        this.note = h("div.note");
        const cmds = h(
            "div.card",
            h("h4", "From the command line"),
            h("p.muted", "The page lives in this server, so it neither unloads it nor changes the default model:"),
            ...["dcide unload", "dcide models use NAME", "dcide fetch --audio"].map((c) => h("div.row", h("code", c), button("Copy", async () => (await copy(c)) && status("Copied"), { class: "small" }))),
        );
        this.el = h(
            "div.view.models",
            h("div.col.left", h("h3", "Loaded"), this.statusBox, this.fetchBar, h("h3", "Speech model"), this.speechBox, cmds),
            h(
                "div.col.right.wide",
                h("h3", "Decision models"),
                h("div.tablewrap", this.table),
                h("div.card",
                    h("h4", "Load another in its place"),
                    h("div.row.wrap", field("Model", this.pick), field("Runs on", this.device), this.loadBtn, this.cancelBtn),
                    h("div.muted.small", "Questions asked while it loads wait for it; the one held now finishes what it is answering first."),
                    this.note,
                    this.again,
                ),
            ),
        );
        if (!app.info.load) {
            // The tab stays, to show what is held; changing it is the
            // operator's to allow.
            for (const el of [this.loadBtn, this.cancelBtn, this.pick, this.device]) el.disabled = true;
            this.note.className = "note locked";
            fill(
                this.note,
                "This server does not load or download models for the page. Its operator allows it by starting it with ",
                h("code", "--http-allow-model-changes"),
                ".",
            );
        }
    }

    async refreshModels() {
        try {
            const r = await call("models");
            this.models = r.models;
            fill(
                this.table,
                h("thead", h("tr", ["", "model", "reads", "size", "downloaded", "licence"].map((t) => h("th", t)))),
                h(
                    "tbody",
                    r.models.map((m) =>
                        h(
                            "tr",
                            { class: m.loaded ? "on" : "", onclick: () => (this.pick.value = m.name) },
                            h("td", m.loaded ? "● loaded" : m.default ? "default" : ""),
                            h("td", h("strong", m.name), h("div.muted.small", m.label)),
                            h("td", (m.modalities || []).join(", ")),
                            h("td.num", m.size ? humanBytes(m.size) : ""),
                            h("td", m.cached ? "yes" : r.offline ? "no (offline)" : app.info.load ? "no: loading downloads it" : "no"),
                            h("td.small", m.license || ""),
                        ),
                    ),
                ),
            );
            const cur = this.pick.value;
            fill(this.pick, r.models.map((m) => h("option", { value: m.name }, `${m.name}${m.cached ? "" : " (downloads)"}`)));
            this.pick.value = cur || r.models.find((m) => m.loaded)?.name || r.models[0]?.name;
        } catch (e) {
            error(`models: ${e.message}`);
        }
    }

    /* show draws the server's status. */
    show(st) {
        const s = st.status;
        const model = s.info?.model || s.options?.model || app.info.model;
        const rows = [
            ["State", s.state + (s.error ? `: ${s.error}` : "")],
            ["Model", model],
            ["Runs on", s.info ? `${s.info.device}${s.info.fallback ? ` (${s.info.fallback})` : ""}` : s.options?.device || "auto"],
            ["Variant", s.info?.variant],
            ["Loaded in", s.info?.load_seconds ? `${Number(s.info.load_seconds).toFixed(1)} s` : ""],
            ["Since", when(s.started)],
            ["Requests", `${s.requests} (${s.in_flight} in flight)`],
            ["Last used", when(s.last_used)],
            ["Unloads when idle for", s.idle_timeout || "never"],
            ["Version", s.version],
            ["pid", s.pid],
        ];
        fill(this.statusBox, rows.filter(([, v]) => v !== undefined && v !== "").map(([k, v]) => [h("dt", k), h("dd", String(v))]));
        const a = s.asr;
        fill(
            this.speechBox,
            a ? [h("dt", "Model"), h("dd", a.source || s.options?.asr_model || ""), h("dt", "Runs on"), h("dd", a.device), h("dt", "Loaded in"), h("dd", `${Number(a.load_seconds || 0).toFixed(1)} s`)]
                : [h("dt", "State"), h("dd", app.info.speech ? "loaded on first use, by a sound or a transcript" : "none: this server reads no sound"), s.options?.asr_model ? [h("dt", "Model"), h("dd", s.options.asr_model)] : null],
        );
        const f = s.fetch;
        this.fetchBar.hidden = !f;
        if (f) {
            this.fetchBar.max = f.total || 1;
            this.fetchBar.value = f.done || 0;
            this.note.textContent = `Downloading ${f.file}: ${humanBytes(f.done)}${f.total ? ` of ${humanBytes(f.total)}` : ""}`;
        }
        const loading = s.state === "loading";
        this.loadBtn.disabled = loading || !app.info.load;
        this.cancelBtn.disabled = !loading || !this.loading;
        if (this.loading && !loading) {
            this.loading = false;
            if (s.state === "ready") {
                this.note.textContent = `${model} is loaded.`;
                status(`${model} is loaded`);
                this.note.className = "note ok";
                fill(this.again);
                info(`loaded ${model}`);
                app.info.model = model;
            } else {
                this.note.textContent = `It did not load: ${s.error}`;
                this.note.className = "note error";
                if (this.previous) fill(this.again, button(`Load ${this.previous.model} again`, () => this.load(this.previous)));
            }
            this.refreshModels();
        }
    }

    async load(which) {
        const model = which?.model || this.pick.value;
        const device = which?.device || this.device.value;
        const st = app.lastStatus?.status;
        this.previous = st ? { model: st.info?.model || st.options?.model || app.info.model, device: st.options?.device || "auto" } : null;
        try {
            await call("models/load", { body: { model, device } });
            this.loading = true;
            this.note.textContent = `Loading ${model}…`;
            this.note.className = "note";
            fill(this.again);
            status(`Loading ${model} in place of the one held`);
            app.pollFast?.();
        } catch (e) {
            this.note.textContent = e.message;
            this.note.className = "note error";
        }
    }

    async cancelLoad() {
        await call("models/cancel", { body: {} }).catch((e) => error(e.message));
    }
}
