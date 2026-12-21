/* The Settings tab: how this page looks and asks (kept in this browser),
 * the server's own settings (read-only: its command line and environment
 * set them), and what this browser keeps, with the buttons that clear it. */

import { setKey } from "./api.js";
import { app, info, savePrefs, status } from "./app.js";
import { button, confirmDialog, field, fill, h, select } from "./dom.js";
import * as store from "./store.js";

export class SettingsView {
    constructor({ applyTheme }) {
        const p = app.prefs;
        this.applyTheme = applyTheme;
        this.theme = select([["system", "as the system"], ["light", "light"], ["dark", "dark"]], p.theme, { onchange: () => this.save() });
        this.threshold = h("input.small", { type: "text", value: String(p.threshold), oninput: () => this.save() });
        this.minSide = h("input.small", { type: "number", min: 0, value: String(p.minFrameSide || ""), placeholder: "server's", oninput: () => this.save() });
        this.jobs = h("input.small", { type: "number", min: 1, max: 16, value: String(p.jobs), oninput: () => this.save() });
        this.server = h("dl.kv");
        this.counts = h("dl.kv");
        this.el = h(
            "div.view.settings",
            h(
                "div.col.left",
                h("h3", "This page"),
                h("p.muted", "Kept in this browser only."),
                field("Theme", this.theme),
                field("Yes from", this.threshold, "The probability of yes that counts as yes, for new asks (--threshold)"),
                field("Smallest frame side", this.minSide, "--min-frame-side: the short side, in pixels, auto segments keep frames at (empty: the server's)"),
                field("Batch items at once", this.jobs),
                h("h3", "API key"),
                h("p.muted", app.info.auth ? "This server wants a key; the page keeps it for this tab only." : "This server answers this machine without a key."),
                button("Forget the key", () => {
                    setKey("");
                    status("The key is forgotten: the page asks for it again when it needs it");
                }, { disabled: !app.info.auth }),
            ),
            h(
                "div.col.mid",
                h("h3", "The server"),
                h("p.muted", "Set by its command line or environment (dcide serve --help); the Models tab loads another model."),
                this.server,
            ),
            h(
                "div.col.right",
                h("h3", "Kept in this browser"),
                h("p.muted", "Flows, test sets, saved asks, the history and the files they name are kept by this browser, for this address only: http://127.0.0.1:8080 and http://localhost:8080 keep two. Export what is worth keeping anywhere else (Flows ▸ Save as file, File ▸ Save ask)."),
                this.counts,
                h(
                    "div.buttons.col",
                    button("Clear history…", () => this.clear(["history", "reports"], "the history: every run, and the test reports")),
                    button("Clear saved flows and tests…", () => this.clear(["flows", "tests", "reports"], "every saved flow and test set (the built-in examples stay)")),
                    button("Clear saved asks and batches…", () => this.clear(["saved"], "every saved ask and batch")),
                    button("Clear everything…", () => this.clearAll(), { class: "danger" }),
                ),
            ),
        );
    }

    save() {
        const t = Number(this.threshold.value);
        savePrefs({
            theme: this.theme.value,
            threshold: Number.isFinite(t) ? t : 0.5,
            minFrameSide: Math.max(0, Number(this.minSide.value) || 0),
            jobs: Math.max(1, Math.min(16, Number(this.jobs.value) || 2)),
        });
        store.setPrefs(app.prefs);
        this.applyTheme();
    }

    async refresh() {
        const n = {};
        for (const s of store.STORES) n[s] = await store.count(s);
        fill(
            this.counts,
            [
                ["Flows", n.flows],
                ["Test sets", n.tests],
                ["Runs in the history", n.history],
                ["Saved asks and batches", n.saved],
                ["Files they name", n.blobs],
            ].map(([k, v]) => [h("dt", k), h("dd", String(v))]),
        );
        return n;
    }

    showServer(st) {
        if (!st) return;
        const s = st.settings || {};
        const o = st.status?.options || {};
        const rows = [
            ["Model", o.model || s.model || "default"],
            ["Runs on", o.device || s.device || "auto"],
            ["A model folder", s.model_dir ? "yes" : "no"],
            ["Own cache folder", s.cache_dir ? "yes" : "no ($DCIDE_CACHE_DIR unset)"],
            ["Never downloads", s.offline ? "yes" : "no"],
            ["Fetches GPU libraries", s.fetch_gpu ? "yes" : "no"],
            ["Threads", o.threads || "ONNX Runtime's default"],
            ["Max tokens a row", o.max_tokens || "the model's"],
            ["Speech model", o.asr_model || (app.info.speech ? "the default" : "none")],
            ["HTTP", st.status?.http],
            ["MCP at /mcp", st.status?.mcp ? "yes" : "no"],
            ["Unloads when idle for", st.status?.idle_timeout || "never"],
        ];
        fill(this.server, rows.map(([k, v]) => [h("dt", k), h("dd", String(v ?? ""))]));
    }

    async clear(stores, what) {
        const n = await this.refresh();
        const total = stores.reduce((a, s) => a + (n[s] || 0), 0);
        if (!(await confirmDialog("Clear", `Remove ${what} from this browser? ${total} item${total === 1 ? "" : "s"} will go, and cannot be brought back.`, "Clear"))) return;
        for (const s of stores) await store.clear(s);
        await store.removeUnusedBlobs();
        info(`cleared ${what}`);
        await this.refresh();
        app.views.flows?.refreshLibrary();
        app.views.flows?.history.refresh();
    }

    async clearAll() {
        const n = await this.refresh();
        const total = Object.values(n).reduce((a, b) => a + b, 0);
        if (!(await confirmDialog("Clear everything", `Remove everything this page keeps in this browser: flows, tests, saved asks, the history, the files they name (${total} items), and these settings?`, "Clear everything"))) return;
        await store.clearAll();
        location.reload();
    }
}
