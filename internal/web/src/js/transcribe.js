/* The Transcribe tab: what sound and video say, written down by the
 * server's speech model. The same as dcide transcribe. */

import { stream, withMedia } from "./api.js";
import { app, error, status, warn } from "./app.js";
import { button, download, fill, h, humanBytes, pickFiles, seconds } from "./dom.js";
import { tsvEscape } from "./formats.js";
import { ProgressBar } from "./progress.js";

export class TranscribeView {
    constructor() {
        this.files = [];
        this.results = [];
        this.list = h("ul.files");
        this.start = h("input.small", { type: "text", placeholder: "0" });
        this.end = h("input.small", { type: "text", placeholder: "end" });
        this.runBtn = button("Transcribe  (Ctrl+Enter)", () => this.run(), { class: "accent" });
        this.cancelBtn = button("Cancel", () => this.cancel(), { disabled: true });
        this.progress = new ProgressBar();
        this.note = h("div.note");
        this.out = h("div.transcripts");
        const speech = app.info.speech;
        const drop = h(
            "div.col.left",
            h("div.row", h("h3", "Sound and video"), h("span.grow"), button("Add files…", async () => this.add(await pickFiles({ accept: "audio/*,video/*" }))), button("Clear", () => {
                this.files = [];
                this.render();
            })),
            this.list,
            h("div.muted.small", "Drop files here."),
            h("div.row", h("label.inline", "From ", this.start, "s"), h("label.inline", "to ", this.end, "s")),
            h("div.muted.small", "The language and device are the server's (dcide serve --language, --asr-device)."),
            h("div.row", this.runBtn, this.cancelBtn),
            this.progress.el,
            this.note,
        );
        drop.addEventListener("dragover", (e) => e.preventDefault());
        drop.addEventListener("drop", (e) => {
            e.preventDefault();
            this.add([...(e.dataTransfer?.files || [])]);
        });
        const save = (fmt) => button(`Save .${fmt}`, () => this.save(fmt));
        this.el = h(
            "div.view.transcribe",
            drop,
            h("div.col.right.wide", h("div.row", h("h3", "What is said"), h("span.grow"), save("txt"), save("tsv"), save("jsonl")), this.out),
        );
        if (!speech) {
            this.runBtn.disabled = true;
            this.note.textContent = "This server has no speech model: it was started without one.";
            this.note.className = "note error";
        }
        this.render();
    }

    add(fs) {
        this.files.push(...fs);
        this.render();
    }

    render() {
        fill(this.list, this.files.length ? this.files.map((f, i) => h("li", h("span.name", f.name), h("span.info.muted", humanBytes(f.size)), button("×", () => {
            this.files.splice(i, 1);
            this.render();
        }, { class: "icon" }))) : h("li.muted.empty", "Add a sound or video file."));
    }

    async run() {
        if (this.ctl || !app.info.speech) return;
        if (!this.files.length) {
            this.note.textContent = "Add a sound or video file.";
            this.note.className = "note error";
            return;
        }
        const num = (el, what) => {
            const t = el.value.trim();
            if (!t) return 0;
            const n = Number(t);
            if (!Number.isFinite(n) || n < 0) throw new Error(`${what} is a number of seconds`);
            return n;
        };
        let start, end;
        try {
            start = num(this.start, "The start");
            end = num(this.end, "The end");
        } catch (e) {
            this.note.textContent = e.message;
            this.note.className = "note error";
            return;
        }
        this.ctl = new AbortController();
        this.busy(true);
        this.results = [];
        fill(this.out);
        try {
            await withMedia(async (id) => {
                const inputs = [];
                for (const f of this.files) inputs.push({ name: f.name, media: await id(f, f.name) });
                this.note.textContent = "Reading the files…";
                this.note.className = "note";
                await stream("transcribe", { inputs, start, end }, (m) => {
                    if (m.loading) this.note.textContent = "Loading the speech model, then writing down…";
                    else if (m.item) {
                        const r = m.item;
                        this.results.push(r);
                        this.out.append(h("div.card", h("h4", r.input), h("div.muted.small", `${seconds(r.duration)} of sound, written down in ${seconds(r.seconds)}`), h("p.transcript", r.text || "(nothing said)")));
                        this.note.textContent = `Written down ${this.results.length} of ${this.files.length}…`;
                    } else if (m.progress) this.progress.show(m.progress);
                    else if (m.error) throw new Error(m.error);
                }, this.ctl.signal);
            });
            this.note.textContent = `Done: ${this.results.length} written down.`;
            this.note.className = "note ok";
            status(`Transcribed ${this.results.length}`);
        } catch (e) {
            if (e.name === "AbortError") {
                this.note.textContent = "Cancelled.";
                this.note.className = "note";
            } else {
                this.note.textContent = e.message;
                this.note.className = "note error";
                error(`transcribe: ${e.message}`);
            }
        } finally {
            this.ctl = null;
            this.busy(false);
        }
    }

    busy(on) {
        this.runBtn.disabled = on || !app.info.speech;
        this.cancelBtn.disabled = !on;
        if (on) this.progress.start("sending the files");
        else this.progress.stop();
    }

    cancel() {
        this.ctl?.abort();
    }

    save(fmt) {
        if (!this.results.length) return warn("nothing to save yet: transcribe first");
        let out = "";
        for (const r of this.results) {
            if (fmt === "txt") out += r.text + "\n";
            else if (fmt === "tsv") out += `${tsvEscape(r.input)}\t${tsvEscape(r.text)}\n`;
            else out += JSON.stringify({ input: r.input, text: r.text, words: r.words, seconds: r.seconds }) + "\n";
        }
        download(`transcript.${fmt}`, out, "text/plain");
    }
}
