/* The inputs a question is about: files (added, dropped or pasted; sent to
 * the server once, as they are added) and text typed in, with how videos
 * and sounds are read. A selected file is shown: a picture, a video's
 * frames as the model reads them, a sound to play, a text. */

import { call, upload, withMedia } from "./api.js";
import { button, fill, h, pickFiles, s, seconds, select } from "./dom.js";
import { dropped, MAX_FILES, pickedItems, takeFolder } from "./files.js";
import { getBlob, putBlob } from "./store.js";

/* Picture shows a picture with boxes drawn on it, in one SVG so the boxes
 * sit exactly on the picture however it is scaled. Boxes are fractions of
 * its size: top, bottom, left, right. */
export class Picture {
    constructor() {
        this.image = s("image", { x: 0, y: 0, width: 1000, height: 1000, preserveAspectRatio: "none" });
        this.layer = s("g");
        this.svg = s("svg", { viewBox: "0 0 1000 1000", preserveAspectRatio: "xMidYMid meet", role: "img" }, this.image, this.layer);
        this.el = h("div.picture", this.svg);
        this.url = null;
        this.size = { w: 1000, h: 1000 };
        this.list = [];
    }

    show(blob) {
        if (this.url) URL.revokeObjectURL(this.url);
        this.url = blob ? URL.createObjectURL(blob) : null;
        return this.showURL(this.url || "", true);
    }

    showURL(src, own = false) {
        if (!own && this.url) {
            URL.revokeObjectURL(this.url);
            this.url = null;
        }
        this.image.setAttribute("href", src);
        this.list = [];
        this.draw();
        if (src) {
            const img = new Image();
            img.onload = () => {
                if (this.image.getAttribute("href") !== src) return;
                this.size = { w: img.naturalWidth || 1000, h: img.naturalHeight || 1000 };
                this.draw();
            };
            img.src = src;
        }
        return this;
    }

    boxes(list) {
        this.list = list || [];
        this.draw();
    }

    draw() {
        const { w, h: ht } = this.size;
        this.svg.setAttribute("viewBox", `0 0 ${w} ${ht}`);
        this.svg.style.aspectRatio = `${w} / ${ht}`;
        this.image.setAttribute("width", w);
        this.image.setAttribute("height", ht);
        const stroke = Math.max(2, Math.min(w, ht) / 200);
        const font = Math.max(12, Math.min(w, ht) / 28);
        this.layer.replaceChildren();
        for (const b of this.list) {
            const x = w * b.left, y = ht * b.top, bw = w * (b.right - b.left), bh = ht * (b.bottom - b.top);
            this.layer.append(s("rect", { x, y, width: Math.max(1, bw), height: Math.max(1, bh), class: `box m${b.mark ?? 0}`, "stroke-width": b.thick ? stroke * 1.5 : stroke }));
            if (b.label) this.layer.append(s("text", { x: x + stroke * 2, y: y + font * 1.1, class: `boxlabel m${b.mark ?? 0}`, "font-size": font, "stroke-width": font / 6 }, b.label));
        }
    }
}

/* VideoView shows a video's frames as the model reads them: one large,
 * the pass's frames in a strip below, the passes in a bar under that; or
 * the pass's frames all at once, in a grid. */
export class VideoView {
    constructor() {
        this.frame = new Picture();
        this.label = h("div.muted.small");
        this.strip = h("div.strip");
        this.passes = h("div.passes");
        this.note = h("div.muted.small");
        this.gridBtn = button("Grid", () => this.toggleGrid(), { title: "All of the pass's frames at once" });
        this.el = h(
            "div.video",
            h("div.row", button("◀", () => this.step(-1), { class: "icon", title: "Previous frame (←)" }), button("▶", () => this.step(1), { class: "icon", title: "Next frame (→)" }), this.label, h("span.grow"), this.gridBtn),
            this.frame.el,
            this.strip,
            this.passes,
            this.note,
        );
        this.el.tabIndex = 0;
        this.el.addEventListener("keydown", (e) => {
            if (e.key === "ArrowLeft") this.step(-1);
            else if (e.key === "ArrowRight") this.step(1);
            else return;
            e.preventDefault();
        });
        this.cache = new Map();
        this.grid = false;
    }

    /* load reads how blob is cut into passes under opts. */
    async load(blob, name, opts) {
        this.blob = blob;
        this.name = name;
        this.opts = opts;
        this.cache.clear();
        this.note.textContent = "Reading the video…";
        fill(this.strip);
        fill(this.passes);
        try {
            this.plan = await withMedia(async (id) => call("frames/plan", { body: { media: await id(blob, name), ...opts } }));
        } catch (e) {
            this.note.textContent = e.message;
            this.plan = null;
            return;
        }
        const p = this.plan;
        this.note.textContent = p.Whole ? `One pass: frames ${p.Width}×${p.Height}` : `${p.passes} segments of ${(p.Ends[0] - p.Starts[0]).toFixed(1)}s: frames ${p.Width}×${p.Height} (whole, ${p.WholeWidth}×${p.WholeHeight})`;
        fill(
            this.passes,
            p.Starts.map((st, i) => button(`${seconds(st)}`, () => this.goPass(i, 0), { class: "pass", title: `${seconds(st)}–${seconds(p.Ends[i])}` })),
        );
        this.passes.hidden = p.passes < 2;
        await this.goPass(0, 0);
    }

    async goPass(n, at) {
        if (!this.plan) return;
        this.pass = n;
        [...this.passes.children].forEach((b, i) => b.classList.toggle("on", i === n));
        let got = this.cache.get(n);
        if (!got) {
            this.label.textContent = "Reading the frames…";
            try {
                got = await withMedia(async (id) => call("frames/pass", { body: { media: await id(this.blob, this.name), ...this.opts, pass: n } }));
            } catch (e) {
                this.label.textContent = e.message;
                return;
            }
            this.cache.set(n, got);
            if (this.cache.size > 6) this.cache.delete(this.cache.keys().next().value);
        }
        this.cur = got;
        this.at = at < 0 ? got.frames.length - 1 : Math.min(at, got.frames.length - 1);
        this.draw();
    }

    draw() {
        const f = this.cur?.frames?.[this.at];
        if (!f) return;
        this.label.textContent = `pass ${this.pass + 1} of ${this.plan.passes} · frame ${this.at + 1} of ${this.cur.frames.length} · ${seconds(f.time)} · ${f.w}×${f.h}`;
        this.frame.el.hidden = this.grid;
        this.frame.showURL(f.src);
        fill(
            this.strip,
            this.cur.frames.map((fr, i) =>
                h("img", { src: fr.src, alt: seconds(fr.time), title: seconds(fr.time), class: i === this.at ? "on" : "", onclick: () => {
                    this.at = i;
                    this.grid = false;
                    this.draw();
                } }),
            ),
        );
        this.strip.classList.toggle("grid", this.grid);
        this.gridBtn.classList.toggle("on", this.grid);
    }

    toggleGrid() {
        this.grid = !this.grid;
        this.draw();
    }

    async step(d) {
        if (!this.cur) return;
        const i = this.at + d;
        if (i >= 0 && i < this.cur.frames.length) {
            this.at = i;
            this.draw();
        } else if (i < 0 && this.pass > 0) await this.goPass(this.pass - 1, -1);
        else if (i >= this.cur.frames.length && this.pass < this.plan.passes - 1) await this.goPass(this.pass + 1, 0);
    }

    /* seekTime shows the frame at t seconds into the clip. */
    async seekTime(t) {
        if (!this.plan) return;
        let n = this.plan.Starts.findIndex((st, i) => t >= st && t < this.plan.Ends[i]);
        if (n < 0) n = this.plan.passes - 1;
        await this.goPass(n, 0);
        let best = 0;
        this.cur.frames.forEach((f, i) => {
            if (Math.abs(f.time - t) < Math.abs(this.cur.frames[best].time - t)) best = i;
        });
        this.at = best;
        this.draw();
    }
}

const KIND_WORDS = { text: "text", json: "JSON", image: "picture", video: "video", audio: "sound" };

/* Inputs is the inputs panel. Several files are asked about (in flow mode,
 * run over) each on its own unless told otherwise. In flow mode clash (given the text inputs) is the
 * ask node that would read two texts at once, "" for none. */
export class Inputs {
    constructor({ flow = false, patterns = () => [], onchange, onselect, clash } = {}) {
        this.flow = flow;
        this.files = []; // {file, name, kind, info, error, media}
        this.onchange = onchange || (() => {});
        this.onselect = onselect || (() => {});
        this.clash = clash || (() => "");
        this.list = h("ul.files", { tabIndex: 0 });
        this.text = h("textarea", { rows: 6, placeholder: flow ? "Text to run the flow over (optional)" : "Or type the text to ask about", oninput: () => this.changed() });
        this.textKind = select(["auto", "text", "json"], "auto", { title: "How the text box is read: detected, as text, or as JSON (-t)", onchange: () => this.changed() });
        this.start = h("input.small", { type: "text", placeholder: "0", title: "--start: seconds into each video and sound to read from", oninput: () => this.changed(true) });
        this.end = h("input.small", { type: "text", placeholder: "end", title: "--end: seconds to read to (empty: the end)", oninput: () => this.changed(true) });
        this.noAudio = h("input", { type: "checkbox", title: "--no-audio: read videos' frames only, not their sound tracks", onchange: () => this.changed() });
        this.segMode = select([["", "auto"], ["whole", "whole clip"], ["every", "every"]], "", { title: "--segment: how a long video is read: in segments the model picks, whole, or every N seconds", onchange: () => {
            this.segSecs.disabled = this.segMode.value !== "every";
            this.changed(true);
        } });
        this.segSecs = h("input.small", { type: "text", value: "30", disabled: true, oninput: () => this.changed(true) });
        this.each = select([["together", "together, as one input"], ["each", "each file on its own"]], "each", {
            title: flow ? "Each file on its own: a run a file, with the text box beside each. Together: one run, whose Ask nodes read all the files, or the ones they name under Reads" : "Each file on its own: an answer a file, with the text box beside each (--each files). Together: one answer about all the files at once, such as two pictures to compare",
            onchange: () => {
                this.eachChosen = true;
                this.changed();
            },
        });
        this.eachRow = h("label.inline", flow ? "Run over the files " : "Ask about the files ", this.each);
        this.eachChosen = false;
        this.patterns = patterns;
        this.took = h("div.muted.small", { hidden: true });
        this.note = h("div.note");
        this.preview = h("div.preview");
        this.picture = new Picture();
        this.video = new VideoView();
        this.selected = -1;
        this.answers = new Map(); // index -> answer line, in each mode
        const drop = h(
            "div.drop",
            h("div.row",
                h("h3", "Inputs"),
                h("span.grow"),
                button("Add files…", () => this.pick(), { title: "Ctrl+O" }),
                flow ? button("Add folder…", () => this.pickFolder(), { title: "the files in a folder, such as a repository: those the flow's files patterns take, else every text file, but none in dot folders, node_modules and vendor" }) : null,
                button("Remove", () => this.removeSelected()),
                button("Clear", () => this.clear()),
            ),
            this.list,
            this.took,
            this.eachRow,
            h("div.muted.small", "Drop files or folders here, or paste files."),
            this.text,
            h("div.row.wrap", h("label.inline", "Text is read as ", this.textKind)),
            h("details.media",
                h("summary", "Video and sound"),
                h("div.row.wrap",
                    h("label.inline", "From ", this.start, "s"),
                    h("label.inline", "to ", this.end, "s"),
                    h("label.inline", this.noAudio, " frames only"),
                    h("label.inline", "Read long videos ", this.segMode, this.segSecs, "s"),
                ),
            ),
            this.note,
        );
        for (const ev of ["dragover", "dragenter"]) drop.addEventListener(ev, (e) => {
            e.preventDefault();
            drop.classList.add("over");
        });
        drop.addEventListener("dragleave", () => drop.classList.remove("over"));
        drop.addEventListener("drop", (e) => {
            e.preventDefault();
            drop.classList.remove("over");
            this.drop(e.dataTransfer);
        });
        drop.addEventListener("paste", (e) => {
            const fs = [...(e.clipboardData?.files || [])];
            if (fs.length && e.target !== this.text) {
                e.preventDefault();
                this.addFiles(fs);
            }
        });
        this.list.addEventListener("keydown", (e) => {
            if (e.key === "Delete" || e.key === "Backspace") this.removeSelected();
            else if (e.key === "ArrowDown") this.selectIndex(Math.min(this.files.length - 1, this.selected + 1));
            else if (e.key === "ArrowUp") this.selectIndex(Math.max(0, this.selected - 1));
        });
        this.el = h("section.inputs", drop, this.preview);
        this.render();
    }

    async pick() {
        this.addFiles(await pickFiles());
    }

    async pickFolder() {
        const files = await pickFiles({ directory: true });
        if (files.length) await this.addFolder((files[0].webkitRelativePath || "folder").split("/")[0], pickedItems(files));
    }

    async drop(data) {
        try {
            const { files, folders } = await dropped(data);
            await this.addFiles(files);
            for (const f of folders) await this.addFolder(f.name, f.items);
        } catch (e) {
            this.say(`the drop could not be read: ${e.message}`, true);
        }
    }

    /* whole are the folders all of whose files are still in the list. */
    whole() {
        return [...(this.roots || [])].filter(([root, n]) => this.files.filter((f) => f.root === root).length === n).map(([root]) => root);
    }

    /* say tells what a folder gave. */
    say(text, bad = false) {
        this.took.textContent = text;
        this.took.className = bad ? "error small" : "muted small";
        this.took.hidden = !text;
    }

    /* addFolder adds the files of a folder that the flow wants, named by
     * their paths in it. */
    async addFolder(root, items) {
        this.say(`Looking through ${root}…`);
        let got;
        try {
            got = await takeFolder(items, this.patterns());
        } catch (e) {
            return this.say(`${root}: ${e.message}`, true);
        }
        const left = got.note ? `; left out ${got.note}` : "";
        const n = got.files.length;
        if (!n) return this.say(`${root}: no file to read${left}`, true);
        if (this.files.length + n > MAX_FILES) return this.say(`${root}: ${n} files, and this page takes ${MAX_FILES} at once: say which under Files in the flow's own panel, or use dcide flow run`, true);
        const taken = new Set(this.files.map((f) => f.name));
        await this.addFiles(got.files.map((f) => f.file), got.files.map((f) => (taken.has(f.path) ? `${root}/${f.path}` : f.path)), root);
        (this.roots ||= new Map()).set(root, n);
        this.say(`${n} ${n === 1 ? "file" : "files"} from ${root}${left}`);
    }

    async addFiles(files, names = [], root = "") {
        files.forEach((file, i) => {
            const entry = { file, name: names[i] || file.name || "file", root, kind: "", info: "sending…", error: "" };
            this.files.push(entry);
            this.send(entry);
        });
        if (files.length) {
            this.selectIndex(this.files.length - files.length);
            this.changed();
        }
    }

    async send(entry) {
        try {
            const m = await upload(entry.file, entry.name);
            Object.assign(entry, { kind: m.kind || "", info: m.info || "", error: m.error || "" });
        } catch (e) {
            entry.error = e.message;
            entry.info = "not sent";
        }
        if (this.files[this.selected] === entry) this.showSelected();
        this.sentT ??= setTimeout(() => { // many files are drawn together
            this.sentT = null;
            this.render();
            this.changed();
        }, 50);
    }

    /* ready waits for every file to be sent and read. */
    async ready() {
        await Promise.all(this.files.map((f) => upload(f.file, f.name).catch(() => null)));
    }

    removeSelected() {
        if (this.selected < 0) return;
        this.files.splice(this.selected, 1);
        this.answers.clear();
        this.selected = Math.min(this.selected, this.files.length - 1);
        this.render();
        this.showSelected();
        this.changed();
    }

    clear() {
        this.files = [];
        this.say("");
        this.answers.clear();
        this.selected = -1;
        this.render();
        this.showSelected();
        this.changed();
    }

    setAnswer(i, line) {
        this.answers.set(i, line);
        this.render();
    }

    clearAnswers() {
        this.answers.clear();
        this.render();
    }

    render() {
        fill(
            this.list,
            this.files.map((f, i) =>
                h(
                    "li",
                    { class: i === this.selected ? "on" : "", onclick: () => this.selectIndex(i), title: f.error || f.name },
                    h("span.kind", { class: f.error ? "bad" : "" }, f.error ? "!" : KIND_WORDS[f.kind] || "…"),
                    h("span.name", f.name),
                    h("span.info.muted", this.answers.has(i) ? this.answers.get(i) : f.error ? "unreadable" : f.info),
                ),
            ),
        );
        if (!this.files.length) this.list.append(h("li.muted.empty", "No files: add some, or type text below."));
    }

    selectIndex(i) {
        this.selected = i;
        this.render();
        this.showSelected();
        this.onselect(i);
    }

    selectedFile() {
        return this.files[this.selected] || null;
    }

    async showSelected() {
        const f = this.selectedFile();
        if (!f) {
            fill(this.preview);
            return;
        }
        if (f.error) {
            fill(this.preview, h("div.error", `${f.name}: ${f.error}`));
            return;
        }
        switch (f.kind) {
            case "image":
                fill(this.preview, this.picture.show(f.file).el);
                break;
            case "video":
                fill(this.preview, this.video.el);
                await this.video.load(f.file, f.name, this.mediaOptions());
                break;
            case "audio": {
                const a = h("audio", { controls: true, src: URL.createObjectURL(f.file) });
                fill(this.preview, a);
                break;
            }
            case "text":
            case "json": {
                if (/\.(docx?|pptx?|xlsx?|pdf|eml|msg|odt|rtf)$/i.test(f.name)) {
                    fill(this.preview, h("div.muted", `Reading the text of ${f.name}…`));
                    let el;
                    try {
                        const r = await withMedia(async (id) => call(`media/${await id(f.file, f.name)}/text`));
                        el = [h("div.muted.small", `The text read of ${f.name}${r.cut ? " (its beginning)" : ""}`), h("pre.source", r.text)];
                    } catch (e) {
                        el = h("div.error", e.message);
                    }
                    if (this.selectedFile() === f) fill(this.preview, el);
                    break;
                }
                const t = await f.file.slice(0, 64 << 10).text();
                if (this.selectedFile() === f) fill(this.preview, h("pre.source", t));
                break;
            }
            default:
                fill(this.preview, h("div.muted", f.info));
        }
    }

    changed(media = false) {
        this.check();
        this.onchange();
        if (media && this.selectedFile()?.kind === "video") this.refreshVideo();
    }

    refreshVideo() {
        clearTimeout(this.vt);
        this.vt = setTimeout(() => {
            const f = this.selectedFile();
            if (f?.kind === "video") this.video.load(f.file, f.name, this.mediaOptions());
        }, 400);
    }

    eachMode() {
        return this.each.value === "each" && this.files.length > 1;
    }

    /* defaultEach picks how a flow's files are run over, until the person
     * picks. */
    defaultEach(on) {
        if (!this.eachChosen) this.each.value = on ? "each" : "together";
        this.check();
    }

    /* setTogether is how files brought back were asked about: with one or
     * none there was nothing to choose. */
    setTogether(on) {
        this.each.value = on && this.files.length > 1 ? "together" : "each";
    }

    hasText() {
        return this.text.value.trim() !== "";
    }

    /* mediaOptions are how videos and sounds are read, as the API takes
     * them; an error when they do not read. */
    mediaOptions() {
        const o = {};
        const num = (el, what) => {
            const t = el.value.trim();
            if (!t) return 0;
            const n = Number(t);
            if (!Number.isFinite(n) || n < 0) throw new Error(`${what} is a number of seconds, not "${t}"`);
            return n;
        };
        o.start = num(this.start, "the start");
        o.end = num(this.end, "the end");
        if (o.end && o.end <= o.start) throw new Error("the end comes after the start");
        o.no_audio = this.noAudio.checked;
        if (this.segMode.value === "whole") o.segment = "whole";
        if (this.segMode.value === "every") {
            const n = Number(this.segSecs.value);
            if (!(n > 0)) throw new Error(`a segment is a positive number of seconds, not "${this.segSecs.value}"`);
            o.segment = String(n);
        }
        const mfs = Number(globalThis.dcidePrefs?.minFrameSide || 0);
        if (mfs > 0) o.min_frame_side = mfs;
        return o;
    }

    count(kind) {
        return this.files.filter((f) => f.kind === kind).length;
    }

    /* check says what is about to be asked, or what is wrong; it returns
     * the problem, or "". */
    check() {
        const inline = this.hasText();
        const textFiles = this.files.filter((f) => f.kind === "text" || f.kind === "json").length;
        const states = textFiles + (inline ? 1 : 0);
        let msg = "", bad = false;
        this.eachRow.hidden = this.files.length < 2;
        const n = this.files.length + (inline ? 1 : 0);
        if (this.flow) {
            msg = n === 0 ? "Add the files to run the flow over, or type text; then ▶ Run (Ctrl+Enter)." : n === 1 ? "Every Ask node reads this input." : this.eachMode() ? `▶ Run runs the flow ${this.files.length} times, once for each file${inline ? ", with the text below beside it" : ""}. Click a file, or its bar, for its result.` : `One run reads all ${n} inputs: each Ask node reads the ones it names under Reads (a file's name, or text), or all of them. A node can read one text at a time, beside pictures and sound.`;
            const texts = this.files.filter((f) => f.kind === "text" || f.kind === "json").map((f) => ({ name: f.name }));
            const box = inline ? [{ name: "text" }] : [];
            const node = this.eachMode() ? texts.map((t) => this.clash([{ ...t, item: true }, ...box])).find(Boolean) : this.clash([...texts, ...box]);
            if (node) {
                msg = this.eachMode()
                    ? `The ${node} node would read a file's text and the text box at once, and the model reads one text at a time: clear the text box, or say under the node's Reads which it reads (item is the file, text the box).`
                    : `The ${node} node would read several texts at once, and the model reads one at a time: ${this.files.length > 1 ? "run over each file on its own, or " : ""}say under the node's Reads which it reads.`;
                bad = true;
            }
        } else if (n === 0) msg = "Add files or type text; then ask with Ctrl+Enter.";
        else if (this.eachMode() && inline && textFiles > 0) {
            msg = "Asked on its own, a text or JSON file and the text box would be two texts in one question: clear the text box.";
            bad = true;
        } else if (this.eachMode()) msg = `Asking about each of the ${this.files.length} files on its own${inline ? ", each with the text below" : ""}. Select a file to see its answer.`;
        else if (states > 1) {
            msg = `One question reads one text or JSON input (sounds and pictures can be added beside it)${this.files.length > 1 ? ": ask about each file on its own" : ""}.`;
            bad = true;
        } else {
            const parts = [];
            if (states === 1) parts.push("a text");
            for (const k of ["image", "video", "audio"]) {
                const c = this.count(k);
                if (c) parts.push(`${c} ${KIND_WORDS[k]}${c === 1 ? "" : "s"}`);
            }
            msg = (this.files.length > 1 ? "Asking one question about " : "Asking about ") + parts.join(", ") + (this.files.length > 1 ? " together." : ".");
        }
        if (this.files.some((f) => f.error)) {
            msg = `${this.files.find((f) => f.error).name}: ${this.files.find((f) => f.error).error}`;
            bad = true;
        }
        this.note.textContent = msg;
        this.note.className = bad ? "note error" : "note";
        return bad ? msg : "";
    }

    /* apiInputs are the inputs as a request takes them: id uploads a file
     * and gives its id. */
    async apiInputs(id, files = this.files) {
        const out = [];
        for (const f of files) out.push({ name: f.name, media: await id(f.file, f.name) });
        if (this.hasText()) out.push({ name: "text", text: this.text.value, kind: this.textKind.value === "auto" ? undefined : this.textKind.value });
        return out;
    }

    /* record is the inputs as flows, tests and the history keep them: text
     * whole, files by the hash they are kept under. */
    async record() {
        const out = [];
        for (const f of this.files) out.push({ name: f.name, path: f.name, blob: await putBlob(f.file, f.name) });
        if (this.hasText()) out.push({ name: "text", text: this.text.value, kind: this.textKind.value === "auto" ? undefined : this.textKind.value });
        return out;
    }

    /* restore puts kept inputs back: files from the browser's store; it
     * returns the names of those it no longer has. */
    async restore(ins, { keepText = false } = {}) {
        this.files = [];
        this.say("");
        if (!keepText) this.text.value = "";
        const missing = [];
        for (const i of ins || []) {
            if (i.text !== undefined && !i.blob && !i.path) {
                this.text.value = i.text;
                if (i.kind) this.textKind.value = i.kind;
                continue;
            }
            const file = i.blob ? await getBlob(i.blob) : null;
            if (!file) {
                missing.push(i.name || i.path);
                continue;
            }
            const entry = { file, name: i.name || i.path || file.name, kind: "", info: "sending…", error: "" };
            this.files.push(entry);
            this.send(entry);
        }
        this.answers.clear();
        this.selected = this.files.length ? 0 : -1;
        this.render();
        this.showSelected();
        this.changed();
        return missing;
    }

    /* firstPicture is the one picture asked about, for the answer's boxes. */
    pictures() {
        return this.files.filter((f) => f.kind === "image");
    }

    saved() {
        return {
            text: this.text.value || undefined,
            read_as: this.textKind.value === "auto" ? undefined : this.textKind.value,
            each: this.eachMode() || undefined,
            start: Number(this.start.value) || undefined,
            end: Number(this.end.value) || undefined,
            no_audio: this.noAudio.checked || undefined,
            segment: this.segMode.value === "whole" ? "whole" : this.segMode.value === "every" ? String(this.segSecs.value) : undefined,
        };
    }

    applySaved(si = {}) {
        this.text.value = si.text || "";
        this.textKind.value = si.read_as || "auto";
        this.setTogether(!si.each);
        this.start.value = si.start ? String(si.start) : "";
        this.end.value = si.end ? String(si.end) : "";
        this.noAudio.checked = !!si.no_audio;
        if (!si.segment) this.segMode.value = "";
        else if (si.segment === "whole") this.segMode.value = "whole";
        else {
            this.segMode.value = "every";
            this.segSecs.value = si.segment;
        }
        this.segSecs.disabled = this.segMode.value !== "every";
        this.changed();
    }
}
