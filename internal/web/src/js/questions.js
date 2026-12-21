/* The question builder: a card a question, and the same questions as the
 * JSON --schema takes. A card is a spec, the fields of internal/session's
 * QuestionSpec, and turns into a question object in the same key order, so
 * a question built here and the same one written as JSON reach the model
 * as the same object. */

import { call } from "./api.js";
import { button, debounce, fill, h, select } from "./dom.js";
import { parse, stringify } from "./ojson.js";

export const KINDS = [
    { label: "Yes/No", type: "noul", help: "The probability that the answer is yes." },
    { label: "Choice", type: "choice", help: "One of the options (or several, with Multiple), with each one's probability." },
    { label: "Score", type: "score", help: "A level on a scale, lowest first, with the distribution over levels." },
    { label: "Number", type: "number", help: "A number read from the input, and where it was read." },
    { label: "Estimate", type: "estimate", help: "A number estimated in a range, with an 80% interval." },
    { label: "Text", type: "text", help: "A piece of the input's text, and where it is." },
    { label: "Date", type: "date", help: "A date read from the input, as YYYY-MM-DD." },
    { label: "Box", type: "box", help: "Where one thing is in the picture (one picture only)." },
    { label: "Boxes", type: "boxes", help: "Where each of up to 16 things is in the picture (one picture only)." },
];

/* newSpec is an empty question of a kind ("estimate" is a number with a
 * range). */
export function newSpec(kind = "noul") {
    const s = { name: "", type: kind === "estimate" ? "number" : kind, text: "" };
    if (kind === "choice") s.options = [["yes", null], ["no", null]];
    if (kind === "score") s.levels = ["low", "medium", "high"];
    if (kind === "estimate") s.range = [0, 100];
    return s;
}

/* kindOf is a spec's kind as the builder shows it. */
export function kindOf(s) {
    return s.type === "number" && s.range ? "estimate" : s.type;
}

/* specToObject is a spec as a d1 question: type, instructions, criteria,
 * then the rest, as QuestionSpec.Object writes it. */
export function specToObject(s) {
    const o = new Map([["type", s.type], ["instructions", s.text || ""]]);
    if (s.options) o.set("criteria", new Map(s.options.map(([n, d]) => [n, d === undefined ? null : d])));
    else if (s.levels) o.set("criteria", [...s.levels]);
    else if (s.ifYes != null || s.ifNo != null) {
        const c = new Map();
        if (s.ifYes != null) c.set("true", s.ifYes);
        if (s.ifNo != null) c.set("false", s.ifNo);
        o.set("criteria", c);
    }
    if (s.multiple) o.set("multiple", true);
    if (s.unit != null && s.unit !== "") o.set("unit", s.unit);
    if (s.range) o.set("range", [...s.range]);
    if (s.step != null && s.step !== "") o.set("step", s.step);
    if (s.max != null && s.max !== "") o.set("max", s.max);
    return o;
}

/* objectToSpec is a written question as a spec, as SpecFromObject reads
 * it. o is a Map. */
export function objectToSpec(name, o) {
    if (!(o instanceof Map)) throw new Error(`${name}: a question is an object`);
    const s = { name, type: o.get("type") || "noul", text: o.get("instructions") || "" };
    if (o.get("multiple") === true) s.multiple = true;
    if (typeof o.get("unit") === "string") s.unit = o.get("unit");
    if (Array.isArray(o.get("range"))) s.range = [...o.get("range")];
    if (o.has("step")) s.step = o.get("step");
    if (o.has("max")) s.max = o.get("max");
    const c = o.get("criteria");
    if (c != null) {
        if (s.type === "choice" && c instanceof Map) s.options = [...c].map(([k, v]) => [k, typeof v === "string" ? v : null]);
        else if (s.type === "score" && Array.isArray(c)) s.levels = c.map(String);
        else if (s.type === "noul" && c instanceof Map) {
            if (typeof c.get("true") === "string") s.ifYes = c.get("true");
            if (typeof c.get("false") === "string") s.ifNo = c.get("false");
        }
    }
    return s;
}

/* specsToSchema is the specs as one question object, the unnamed named
 * q1, q2, ... by their place, as BuildQuestions names them. */
export function specsToSchema(specs) {
    const out = new Map();
    specs.forEach((s, i) => out.set(s.name || `q${i + 1}`, specToObject(s)));
    return out;
}

/* schemaToSpecs reads a question object (or a request with "questions")
 * into specs. */
export function schemaToSpecs(schema) {
    if (schema instanceof Map && schema.has("questions") && schema.get("questions") instanceof Map) schema = schema.get("questions");
    if (!(schema instanceof Map)) throw new Error("the questions are a JSON object, name to question");
    return [...schema].map(([n, q]) => objectToSpec(n, q));
}

export function schemaText(schema) {
    return stringify(schema, 1);
}

/* parseSchema reads schema text. */
export function parseSchema(text) {
    return schemaToSpecs(parse(text));
}

/* optionLines and parseOptionLines are a choice's options as the card
 * edits them: a line each, "name: what it means". */
export function optionLines(options) {
    return (options || []).map(([n, d]) => (d ? `${n}: ${d}` : n)).join("\n");
}

export function parseOptionLines(text) {
    return text
        .split("\n")
        .map((l) => l.trim())
        .filter(Boolean)
        .map((l) => {
            const i = l.indexOf(":");
            if (i < 0) return [l, null];
            const d = l.slice(i + 1).trim();
            return [l.slice(0, i).trim(), d || null];
        });
}

function num(v) {
    const t = String(v ?? "").trim();
    if (t === "") return undefined;
    const n = Number(t);
    return Number.isFinite(n) ? n : t;
}

/* Builder is the question builder: cards, and the JSON tab. */
export class Builder {
    constructor({ onchange } = {}) {
        this.specs = [newSpec("noul")];
        this.onchange = onchange || (() => {});
        this.errors = {};
        this.error = "";
        this.cards = h("div.cards");
        this.json = h("textarea.code", { spellcheck: false, rows: 14, oninput: () => this.jsonEdited() });
        this.jsonNote = h("div.note");
        this.mode = "cards";
        const addMenu = select([["", "+ Add question"], ...KINDS.map((k) => [k.type, `${k.label} — ${k.help}`])], "", {
            class: "add",
            onchange: (e) => {
                const k = e.target.value;
                e.target.value = "";
                if (!k) return;
                this.setFromJSONIfNeeded();
                this.specs.push(newSpec(k));
                this.render();
                this.changed();
                this.cards.lastElementChild?.querySelector("input.text")?.focus();
            },
        });
        this.modeTabs = h(
            "div.seg",
            button("Form", () => this.setMode("cards"), { class: "on" }),
            button("JSON", () => this.setMode("json")),
        );
        this.el = h("section.questions", h("div.row.head", h("h3", "Questions"), this.modeTabs, h("span.grow"), addMenu), this.cards, h("div.jsonpane", { hidden: true }, this.json, this.jsonNote));
        this.check = debounce(() => this.serverCheck(), 250);
        this.render();
    }

    setMode(mode) {
        if (mode === this.mode) return;
        if (mode === "cards" && !this.setFromJSONIfNeeded()) return;
        this.mode = mode;
        const [form, json] = this.modeTabs.children;
        form.classList.toggle("on", mode === "cards");
        json.classList.toggle("on", mode === "json");
        this.cards.hidden = mode !== "cards";
        this.el.querySelector(".jsonpane").hidden = mode !== "json";
        if (mode === "json") this.json.value = schemaText(this.schema());
        else this.render();
    }

    /* setFromJSONIfNeeded takes the JSON tab's text into the cards; false
     * when it does not read. */
    setFromJSONIfNeeded() {
        if (this.mode !== "json") return true;
        try {
            this.specs = parseSchema(this.json.value);
            return true;
        } catch (e) {
            this.jsonNote.textContent = e.message;
            this.jsonNote.className = "note error";
            return false;
        }
    }

    jsonEdited() {
        try {
            this.specs = parseSchema(this.json.value);
            this.jsonNote.textContent = "";
            this.jsonNote.className = "note";
            this.changed();
        } catch (e) {
            this.jsonNote.textContent = e.message;
            this.jsonNote.className = "note error";
        }
    }

    /* schema is the questions as one object. */
    schema() {
        if (this.mode === "json") this.setFromJSONIfNeeded();
        return specsToSchema(this.specs);
    }

    names() {
        return this.specs.map((s, i) => s.name || `q${i + 1}`);
    }

    load(schema) {
        this.specs = schemaToSpecs(schema);
        if (this.mode === "json") this.json.value = schemaText(this.schema());
        this.render();
        this.changed();
    }

    changed() {
        this.check();
        this.onchange();
    }

    async serverCheck() {
        try {
            const r = await call("questions/check", { body: { questions: this.schema() } });
            this.errors = r.errors || {};
            this.error = r.error || "";
        } catch (e) {
            this.errors = {};
            this.error = e.message;
        }
        this.showErrors();
        this.onchange();
    }

    /* problem is what stops the questions being asked, or "". */
    problem() {
        const names = this.names();
        for (const n of names) if (this.errors[n]) return `${n}: ${this.errors[n]}`;
        return this.error;
    }

    showErrors() {
        const names = this.names();
        [...this.cards.children].forEach((card, i) => {
            const e = card.querySelector(".err");
            if (e) e.textContent = this.errors[names[i]] || "";
        });
        this.jsonNote.textContent = this.mode === "json" ? this.problem() : "";
        this.jsonNote.className = this.problem() ? "note error" : "note";
    }

    render() {
        fill(this.cards, this.specs.map((s, i) => this.card(s, i)));
        this.showErrors();
    }

    card(s, i) {
        const edit = (f) => (e) => {
            f(e.target);
            this.changed();
        };
        const kind = select(KINDS.map((k) => [k.type, k.label]), kindOf(s), {
            onchange: (e) => {
                const keep = { name: s.name, text: s.text };
                Object.keys(s).forEach((k) => delete s[k]);
                Object.assign(s, newSpec(e.target.value), keep);
                this.render();
                this.changed();
            },
        });
        const help = KINDS.find((k) => k.type === kindOf(s))?.help || "";
        const body = h("div.kindfields");
        const k = kindOf(s);
        if (k === "noul") {
            body.append(
                h("label.inline", "If yes ", h("input", { type: "text", placeholder: "what yes means (optional)", value: s.ifYes || "", oninput: edit((t) => (s.ifYes = t.value || undefined)) })),
                h("label.inline", "If no ", h("input", { type: "text", placeholder: "what no means (optional)", value: s.ifNo || "", oninput: edit((t) => (s.ifNo = t.value || undefined)) })),
            );
        } else if (k === "choice") {
            body.append(
                h("label.block", "Options, a line each (name: what it means)", h("textarea", { rows: Math.max(3, (s.options || []).length), value: optionLines(s.options), oninput: edit((t) => (s.options = parseOptionLines(t.value))) })),
                h("label.inline", h("input", { type: "checkbox", checked: !!s.multiple, onchange: edit((t) => (s.multiple = t.checked || undefined)) }), " Multiple: any number of them"),
            );
        } else if (k === "score") {
            body.append(h("label.block", "Levels, lowest first, a line each", h("textarea", { rows: Math.max(3, (s.levels || []).length), value: (s.levels || []).join("\n"), oninput: edit((t) => (s.levels = t.value.split("\n").map((l) => l.trim()).filter(Boolean))) })));
        } else if (k === "number" || k === "estimate") {
            body.append(h("label.inline", "Unit ", h("input.small", { type: "text", value: s.unit || "", oninput: edit((t) => (s.unit = t.value || undefined)) })));
            if (k === "estimate") {
                body.append(
                    h("label.inline", "From ", h("input.small", { type: "text", value: s.range?.[0] ?? "", oninput: edit((t) => (s.range = [num(t.value) ?? 0, s.range?.[1] ?? 100])) })),
                    h("label.inline", "to ", h("input.small", { type: "text", value: s.range?.[1] ?? "", oninput: edit((t) => (s.range = [s.range?.[0] ?? 0, num(t.value) ?? 100])) })),
                    h("label.inline", "step ", h("input.small", { type: "text", value: s.step ?? "", oninput: edit((t) => (s.step = num(t.value))) })),
                );
            }
        } else if (k === "boxes") {
            body.append(h("label.inline", "At most ", h("input.small", { type: "number", min: 1, max: 16, value: s.max ?? "", oninput: edit((t) => (s.max = num(t.value))) })));
        }
        const move = (d) => () => {
            const j = i + d;
            if (j < 0 || j >= this.specs.length) return;
            [this.specs[i], this.specs[j]] = [this.specs[j], this.specs[i]];
            this.render();
            this.changed();
        };
        return h(
            "div.card.qcard",
            h(
                "div.row",
                kind,
                h("input.name", { type: "text", placeholder: `q${i + 1}`, title: "Its name in the answers (empty: q1, q2, … by its place)", value: s.name, oninput: edit((t) => (s.name = t.value.trim())) }),
                h("span.grow"),
                button("↑", move(-1), { class: "icon", title: "Up" }),
                button("↓", move(1), { class: "icon", title: "Down" }),
                button("×", () => {
                    this.specs.splice(i, 1);
                    this.render();
                    this.changed();
                }, { class: "icon", title: "Remove" }),
            ),
            h("input.text", { type: "text", placeholder: "The question, e.g. Is the customer asking for a refund?", value: s.text, oninput: edit((t) => (s.text = t.value)) }),
            h("div.muted", help),
            body,
            h("div.err"),
        );
    }
}
