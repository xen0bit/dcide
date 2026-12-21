/* The Batch tab: the Ask tab's questions over many items - files, a
 * folder's files, lines, JSON lines - with each answer listed as it comes,
 * marked by a yes or no, and exported as `dcide --each` prints them. */

import { call, stream, withMedia } from "./api.js";
import { app, error, status, warn } from "./app.js";
import { exportRows, folderFiles } from "./formats.js";
import { button, download, field, fill, h, humanBytes, pickFiles, select } from "./dom.js";
import { toPlain } from "./ojson.js";

const SOURCES = [
    ["files", "Files"],
    ["folder", "A folder"],
    ["lines", "Lines of text"],
    ["jsonl", "JSON lines"],
];

export class BatchView {
    constructor() {
        this.files = [];
        this.folder = [];
        this.source = select(SOURCES, "files", { onchange: () => this.sourceChanged() });
        this.fileList = h("ul.files.small");
        this.list = h("textarea", { rows: 10, placeholder: "One item a line", spellcheck: false });
        this.asJSON = h("input", { type: "checkbox" });
        this.glob = h("input", { type: "text", value: "*", title: "Which files: patterns such as *.jpg, *.png (comma-separated)" });
        this.recurse = h("input", { type: "checkbox", checked: true });
        this.folderNote = h("div.muted.small");
        this.shared = h("input", { type: "checkbox", title: "Each item is asked about with the Ask tab's inputs (its files and text) beside it" });
        this.jobs = h("input.small", { type: "number", min: 1, max: 16, value: String(app.prefs.jobs || 2), title: "--jobs: items read at once; the model answers one at a time" });
        this.unordered = h("input", { type: "checkbox" });
        this.failFast = h("input", { type: "checkbox" });
        this.filter = select([["", "Every answer"], ["yes", "Mark yes"], ["no", "Mark no"]], "", { title: "Mark the items answered yes (or no): one yes/no question only, as -e and --invert-match pick them" });
        this.runBtn = button("Run batch  (Ctrl+Enter)", () => this.run(), { class: "accent" });
        this.cancelBtn = button("Cancel", () => this.cancel(), { disabled: true });
        this.progress = h("progress", { max: 1, value: 0 });
        this.stats = h("div.note");
        this.table = h("table.rows");
        this.detail = h("pre.code.detail");
        this.filesPane = h("div", h("div.row", button("Add files…", async () => this.addFiles(await pickFiles())), button("Clear", () => {
            this.files = [];
            this.renderFiles();
        })), this.fileList);
        this.folderPane = h("div", h("div.row", button("Choose a folder…", async () => {
            this.folder = await pickFiles({ directory: true });
            this.renderFolder();
        })), field("Files matching", this.glob), h("label.inline", this.recurse, " Folders inside too"), this.folderNote);
        this.glob.addEventListener("input", () => this.renderFolder());
        this.recurse.addEventListener("change", () => this.renderFolder());
        this.linesPane = h("div", h("div.row", button("Load a list…", async () => {
            const [f] = await pickFiles({ multiple: false });
            if (f) this.list.value = await f.text();
        }), button("Clear", () => (this.list.value = ""))), this.list, h("label.inline.linesjson", this.asJSON, " Read each line as JSON (-t json)"));
        const left = h(
            "div.col.left",
            h("h3", "Items"),
            field("Each item is", this.source),
            this.filesPane,
            this.folderPane,
            this.linesPane,
            h("fieldset", h("legend", "How"),
                h("label.inline", this.shared, " Give each item the Ask tab's inputs too"),
                field("At once", this.jobs),
                h("label.inline", this.unordered, " Show as they finish (--unordered)"),
                h("label.inline", this.failFast, " Stop at the first failure (--fail-fast)"),
                field("Answers", this.filter),
            ),
            h("div.muted.small", "The questions are the Ask tab's."),
            h("div.row", this.runBtn, this.cancelBtn),
        );
        const exp = select([["", "Export ▾"], ["jsonl", "JSON lines (as --each prints)"], ["tsv", "TSV (item, then each answer)"], ["matches", "The marked items, a line each"]], "", {
            class: "menu",
            onchange: (e) => {
                const f = e.target.value;
                e.target.value = "";
                if (f) this.export(f);
            },
        });
        const right = h("div.col.right.wide", h("div.row", h("h3", "Results"), this.progress, h("span.grow"), exp), this.stats, h("div.tablewrap", this.table), this.detail);
        this.el = h("div.view.batch", left, right);
        this.rows = [];
        this.sourceChanged();
        this.renderFiles();
    }

    sourceChanged() {
        const v = this.source.value;
        this.filesPane.hidden = v !== "files";
        this.folderPane.hidden = v !== "folder";
        this.linesPane.hidden = v !== "lines" && v !== "jsonl";
        this.el?.querySelector(".linesjson")?.toggleAttribute("hidden", v !== "lines");
    }

    addFiles(fs) {
        this.files.push(...fs);
        this.renderFiles();
    }

    renderFiles() {
        fill(this.fileList, this.files.length ? this.files.map((f, i) => h("li", h("span.name", f.name), h("span.info.muted", humanBytes(f.size)), button("×", () => {
            this.files.splice(i, 1);
            this.renderFiles();
        }, { class: "icon" }))) : h("li.muted.empty", "No files yet."));
    }

    folderItems() {
        return folderFiles(this.folder, this.glob.value, this.recurse.checked);
    }

    renderFolder() {
        const n = this.folderItems().length;
        const root = this.folder[0]?.webkitRelativePath?.split("/")[0];
        this.folderNote.textContent = this.folder.length ? `${root || "the folder"}: ${n} of ${this.folder.length} files match` : "No folder chosen.";
    }

    items() {
        switch (this.source.value) {
            case "files":
                return this.files;
            case "folder":
                return this.folderItems();
            default:
                return null;
        }
    }

    async run() {
        if (this.ctl) return;
        const ask = app.views.ask;
        let opts, media;
        try {
            const p = ask.builder.problem();
            if (p) throw new Error(`the questions on the Ask tab: ${p}`);
            opts = ask.options();
            media = ask.inputs.mediaOptions();
        } catch (e) {
            return this.fail(e);
        }
        const schema = ask.builder.schema();
        const items = this.items();
        if (items && !items.length) return this.fail(new Error("add the items to ask about"));
        const names = ask.builder.names();
        this.rows = [];
        this.renderHead(names);
        this.ctl = new AbortController();
        this.busy(true, items ? items.length : (this.list.value.trim() ? this.list.value.trim().split("\n").length : 0));
        const began = Date.now();
        let done = 0, failed = 0, marked = 0;
        try {
            await withMedia(async (id) => {
                const body = {
                    questions: schema,
                    source: items ? "files" : this.source.value,
                    jobs: Number(this.jobs.value) || 2,
                    unordered: this.unordered.checked,
                    fail_fast: this.failFast.checked,
                    mark: this.filter.value || undefined,
                    threshold: ask.thresholdValue(),
                    ...media,
                    options: opts,
                };
                if (items) {
                    body.files = [];
                    for (let i = 0; i < items.length; i++) {
                        this.stats.textContent = `Sending ${i + 1} of ${items.length}…`;
                        body.files.push({ name: items[i].webkitRelativePath || items[i].name, media: await id(items[i], items[i].name) });
                    }
                } else {
                    body.list = this.list.value;
                    body.lines_as_json = this.asJSON.checked;
                }
                if (this.shared.checked) body.shared = await ask.inputs.apiInputs(id);
                this.rows = [];
                done = failed = marked = 0;
                this.renderHead(names);
                await stream("batch", body, (m) => {
                    if (m.row) {
                        done++;
                        if (m.row.error) failed++;
                        if (m.row.marked) marked++;
                        this.addRow(m.row);
                        this.showStats(done, failed, marked, began);
                    } else if (m.error) throw new Error(m.error);
                }, this.ctl.signal);
            });
            status(`Batch: ${done} done, ${failed} failed in ${((Date.now() - began) / 1000).toFixed(1)} s`);
        } catch (e) {
            this.fail(e);
        } finally {
            this.ctl = null;
            this.busy(false);
            this.showStats(done, failed, marked, began);
        }
    }

    renderHead(names) {
        this.names = names;
        fill(this.table, h("thead", h("tr", h("th", "item"), h("th", "result"), names.map((n) => h("th", n)), h("th", "s"))), h("tbody"));
        this.detail.textContent = "";
    }

    addRow(r) {
        this.rows.push(r);
        const i = this.rows.length - 1;
        const filtering = !!this.filter.value;
        let shown = r.shown;
        if (!r.line) shown = shown.split("/").pop();
        if ([...shown].length > 200) shown = [...shown].slice(0, 199).join("") + "…";
        const cells = r.error
            ? [h("td.bad", `failed: ${r.error}`), this.names.map(() => h("td")), h("td")]
            : [
                h("td", filtering ? (r.marked ? "✓ marked" : "") : "ok"),
                (r.scalars || []).map((v) => h("td", /^-?\d+\.\d+$/.test(v) ? Number(v).toFixed(3) : v)),
                h("td.num", Number(r.seconds || 0).toFixed(2)),
            ];
        const tr = h("tr", { class: r.error ? "failed" : filtering ? (r.marked ? "marked" : "dim") : "", onclick: () => this.showDetail(i, tr) }, h("td.item", { title: r.shown }, shown.replace(/\n/g, " ")), cells);
        this.table.querySelector("tbody").append(tr);
        tr.scrollIntoView({ block: "nearest" });
    }

    showDetail(i, tr) {
        this.table.querySelectorAll("tr.on").forEach((t) => t.classList.remove("on"));
        tr.classList.add("on");
        this.detail.textContent = JSON.stringify(this.rows[i].record, null, 2);
    }

    showStats(done, failed, marked, began) {
        let s = this.total ? `${done} of ${this.total} done` : `${done} done`;
        if (this.total) this.progress.value = done;
        if (failed) s += `, ${failed} failed`;
        if (this.filter.value) s += `, ${marked} marked`;
        if (done > 0) {
            const per = (Date.now() - began) / 1000 / done;
            s += ` · ${per.toFixed(2)} s an item`;
            if (this.total > done && this.ctl) s += ` · about ${Math.round(per * (this.total - done))} s left`;
        }
        this.stats.textContent = s;
        this.stats.className = "note";
    }

    busy(on, total = 0) {
        this.runBtn.disabled = on;
        this.cancelBtn.disabled = !on;
        if (on) {
            this.total = total;
            this.progress.max = Math.max(1, total);
            this.progress.value = 0;
        }
    }

    fail(e) {
        if (e.name === "AbortError") {
            this.stats.textContent += " Cancelled.";
            return;
        }
        this.stats.textContent = e.message;
        this.stats.className = "note error";
        error(`batch: ${e.message}`);
    }

    cancel() {
        this.ctl?.abort();
    }

    export(format) {
        if (!this.rows.length) return warn("nothing to export yet: run a batch first");
        const ext = { jsonl: ".jsonl", tsv: ".tsv", matches: ".txt" }[format];
        download(`results${ext}`, exportRows(this.rows, format), "text/plain");
    }

    /* setup is the batch as a .dcide file holds it (session.BatchSetup). */
    setup() {
        const src = this.source.value;
        const out = { source: src };
        if (src === "files") out.items = this.files.map((f) => f.name);
        if (src === "folder") {
            out.folder = this.folder[0]?.webkitRelativePath?.split("/")[0] || "";
            out.glob = this.glob.value;
            out.recurse = this.recurse.checked;
        }
        if (src === "lines" || src === "jsonl") out.items = this.list.value.split("\n").filter((l) => l.trim());
        if (src === "lines" && this.asJSON.checked) out.lines_as_json = true;
        if (this.shared.checked) out.shared_inputs = true;
        out.jobs = Number(this.jobs.value) || undefined;
        if (this.unordered.checked) out.unordered = true;
        if (this.failFast.checked) out.fail_fast = true;
        if (this.filter.value) out.mark = this.filter.value;
        return out;
    }

    async apply(b, blobs) {
        b = toPlain(b || {});
        const missing = [];
        this.source.value = b.source === "follow" ? "lines" : b.source || "files";
        if (b.source === "follow") warn("a browser cannot follow a growing file: give the lines instead");
        this.files = [];
        if (b.source === "files") {
            const { getBlob } = await import("./store.js");
            for (const name of b.items || []) {
                const f = blobs?.[name] ? await getBlob(blobs[name]) : null;
                if (f) this.files.push(f);
                else missing.push(name);
            }
        }
        if (b.source === "lines" || b.source === "jsonl") this.list.value = (b.items || []).join("\n");
        if (b.source === "folder") {
            this.glob.value = b.glob || "*";
            this.recurse.checked = !!b.recurse;
            this.folder = [];
            missing.push(`the folder ${b.folder || ""} (choose it again)`);
        }
        this.asJSON.checked = !!b.lines_as_json;
        this.shared.checked = !!b.shared_inputs;
        this.jobs.value = String(b.jobs || 2);
        this.unordered.checked = !!b.unordered;
        this.failFast.checked = !!b.fail_fast;
        this.filter.value = b.mark || "";
        this.sourceChanged();
        this.renderFiles();
        this.renderFolder();
        return missing;
    }
}

export { call };
