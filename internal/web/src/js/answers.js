/* An answer, drawn as the window draws it: a card a question, with the
 * probabilities as bars, a score's distribution, an estimate's interval,
 * the span each read points at marked in the text, boxes on the picture,
 * and each video segment's own answer along a timeline; and the same as
 * JSON, and as the lines `dcide -a` prints. */

import { copy, fill, h, pct, s, seconds, short, tabs } from "./dom.js";

export const MARKS = 6; // colours, --m0 … --m5

/* questionInfo is a question object (a Map) as a card needs it. */
function questionInfo(q) {
    if (!(q instanceof Map)) return {};
    const c = q.get("criteria");
    return {
        text: q.get("instructions") || "",
        options: q.get("type") === "choice" && c instanceof Map ? [...c.keys()] : null,
        range: Array.isArray(q.get("range")) ? q.get("range") : null,
    };
}

/* envelope is a result as `dcide` prints it with --json. */
export function envelope(res) {
    const answers = {};
    for (const n of res.names) answers[n] = res.answers[n];
    const out = { answers, input_tokens: res.input_tokens, seconds: res.seconds, device: res.device };
    if (res.fallback) out.fallback = res.fallback;
    if (res.segments) out.segments = res.segments;
    return out;
}

function bars(items, threshold = -1) {
    const svgW = 380, rowH = 20, labelW = 130, pctW = 46, barW = svgW - labelW - pctW;
    const g = s("svg.bars", { viewBox: `0 0 ${svgW} ${items.length * rowH + 4}`, width: svgW, height: items.length * rowH + 4, role: "img" });
    items.forEach((b, i) => {
        const y = 2 + i * rowH;
        let name = b.name;
        if ([...name].length > 18) name = [...name].slice(0, 17).join("") + "…";
        g.append(
            s("text", { x: labelW - 6, y: y + rowH / 2 + 4, "text-anchor": "end", class: b.strong ? "strong" : "muted" }, name),
            s("rect", { x: labelW, y: y + 4, width: barW, height: rowH - 8, class: "track" }),
            s("rect", { x: labelW, y: y + 4, width: Math.max(0, Math.min(1, b.p)) * barW, height: rowH - 8, class: b.strong ? "fill strong" : "fill" }),
            s("text", { x: labelW + barW + 6, y: y + rowH / 2 + 4, class: b.strong ? "strong" : "muted" }, pct(b.p)),
        );
    });
    if (threshold >= 0) {
        const x = labelW + barW * threshold;
        g.append(s("line", { x1: x, y1: 0, x2: x, y2: items.length * rowH + 4, class: "threshold" }));
    }
    return g;
}

function interval(lo, mid, hi, range) {
    const width = 380, height = 34, pad = 20;
    let min = lo, max = hi;
    if (range) [min, max] = range;
    if (!(max > min)) max = min + 1;
    const x = (v) => pad + ((width - 2 * pad) * (v - min)) / (max - min);
    return s(
        "svg.interval",
        { viewBox: `0 0 ${width} ${height}`, width, height },
        s("line", { x1: pad, y1: 12, x2: width - pad, y2: 12, class: "track" }),
        s("rect", { x: x(lo), y: 6, width: Math.max(1, x(hi) - x(lo)), height: 12, class: "band" }),
        s("line", { x1: x(mid), y1: 2, x2: x(mid), y2: 22, class: "mid" }),
        s("text", { x: pad, y: 31, class: "muted" }, short(min)),
        s("text", { x: width - pad, y: 31, "text-anchor": "end", class: "muted" }, short(max)),
    );
}

/* segmentBar is one answer as a bar: how tall (0 to 1), whether it stands
 * out, and a label. choice is the whole video's, for its segments. */
export function segmentBar(m, typ, { levels = 0, threshold = 0.5, choice = undefined } = {}) {
    if (typ === "noul") {
        const v = Number(m.noul);
        return { v, strong: v >= threshold, label: "" };
    }
    if (typ === "choice" && m.choices) return { v: m.choices.length ? 1 : 0.08, strong: m.choices.length > 0, label: m.choices.join(",") };
    if (typ === "choice") return { v: Number(m.confidence), strong: choice === undefined || (m.choice || "") === choice, label: m.choice || "" };
    if (typ === "score") return { v: levels > 0 ? Number(m.score) / levels : 0, strong: true, label: short(m.score) };
    const v = Number(("found" in m ? m.found : m.confidence) ?? 0);
    return { v, strong: v >= 0.5, label: m[typ] != null && typeof m[typ] !== "object" ? String(m[typ]) : "" };
}

/* timeline draws an answer's segments along the video: each one's own
 * answer as a bar, the threshold across them for a yes or no. */
function timeline(a, segs, threshold, onSegment) {
    const typ = a.type;
    let head = `Each of ${segs.length} segments' answer`;
    if (typ === "noul") {
        const yes = segs.filter((x) => Number(x.noul) >= threshold).length;
        head = `Yes in ${yes} of ${segs.length} segments; ${pct(a.mean)} on average`;
    } else if (typ === "choice") head = `${segs.length} segments, weighed by length`;
    if (onSegment) head += ". Click one for its frames.";
    const width = 380, height = 64, axis = 14;
    const lo = Number(segs[0].start), hi = Number(segs[segs.length - 1].end);
    const svg = s("svg.timeline", { viewBox: `0 0 ${width} ${height + axis}`, width, height: height + axis });
    if (!(hi > lo)) return h("div", h("div.muted", head));
    const xOf = (t) => 2 + ((t - lo) / (hi - lo)) * (width - 4);
    const levels = a.legend ? Object.keys(a.legend).length - 1 : 0;
    for (const m of segs) {
        const start = Number(m.start), end = Number(m.end);
        const { v, strong, label } = segmentBar(m, typ, { levels, threshold, choice: a.choice ?? "" });
        const x0 = xOf(start), x1 = Math.max(xOf(end) - 1, x0 + 1);
        const top = height - Math.max(0, Math.min(1, v)) * (height - 4);
        const g = s("g", { class: onSegment ? "seg click" : "seg" }, s("title", `${seconds(start)}–${seconds(end)}`), s("rect", { x: x0, y: 2, width: x1 - x0, height: height - 2, class: "track" }), s("rect", { x: x0, y: top, width: x1 - x0, height: height - top, class: strong ? "fill strong" : "fill" }));
        if (label && x1 - x0 >= 6 * [...label].length + 4) g.append(s("text", { x: (x0 + x1) / 2, y: Math.max(top - 2, 12), "text-anchor": "middle", class: "small" }, label));
        if (onSegment) g.addEventListener("click", () => onSegment(start));
        svg.append(g);
    }
    if (typ === "noul" && threshold >= 0) {
        const y = height - threshold * (height - 4);
        svg.append(s("line", { x1: 0, y1: y, x2: width, y2: y, class: "threshold dashed" }));
    }
    svg.append(s("text", { x: 2, y: height + axis - 2, class: "muted small" }, seconds(lo)), s("text", { x: width - 2, y: height + axis - 2, "text-anchor": "end", class: "muted small" }, seconds(hi)));
    return h("div.timeline", h("div.muted", head), svg);
}

/* answerBody draws one answer; it returns the element, the boxes to draw
 * on the picture, and the span it marks, if any. */
export function answerBody(a, q, threshold, mark) {
    const info = questionInfo(q);
    const big = (t) => h("div.big", t);
    const el = h("div.answer");
    const out = { el, boxes: [], span: null };
    switch (a?.type) {
        case "noul": {
            const p = Number(a.noul);
            const yes = p >= threshold;
            el.append(h(yes ? "div.big.ok" : "div.big.bad", yes ? "Yes" : "No"), bars([{ name: "yes", p, strong: true }], threshold));
            break;
        }
        case "choice": {
            const probs = a.probabilities || {};
            const chosen = new Set();
            if (typeof a.choice === "string") {
                chosen.add(a.choice);
                el.append(big(a.choice));
            }
            if (Array.isArray(a.choices)) {
                a.choices.forEach((c) => chosen.add(c));
                el.append(big(a.choices.length ? a.choices.join(", ") : "none of them"));
            }
            let items = (info.options || Object.keys(probs)).map((n) => ({ name: n, p: Number(probs[n]) || 0, strong: chosen.has(n) }));
            if (!Array.isArray(a.choices)) items = items.sort((x, y) => y.p - x.p);
            el.append(bars(items));
            break;
        }
        case "score": {
            const probs = a.probabilities || {};
            const legend = a.legend || {};
            const lvl = Math.round(Number(a.score));
            const n = Object.keys(probs).length;
            el.append(big(`${legend[lvl] ?? ""}  (${short(a.score)} of ${n - 1})`));
            const items = [];
            for (let k = 0; k < n; k++) items.push({ name: `${k} ${legend[k] ?? ""}`, p: Number(probs[k]) || 0, strong: k === lvl });
            el.append(bars(items));
            break;
        }
        case "number":
        case "text":
        case "date": {
            if (Array.isArray(a.interval)) {
                const [lo, hi] = a.interval.map(Number);
                el.append(big(`${short(a.number)} ${a.unit || ""}`.trim()), h("div.muted", `80% likely between ${short(lo)} and ${short(hi)}`), interval(lo, Number(a.number), hi, info.range));
                break;
            }
            const v = a[a.type];
            if (v == null) {
                el.append(big("not found"), h("div.muted", `found: ${pct(a.found)}`));
                break;
            }
            let text = typeof v === "number" ? short(v) : String(v);
            if (a.unit) text += ` ${a.unit}`;
            let detail = `found: ${pct(a.found)}`;
            if (a.text && a.text !== text) detail += ` · read from "${a.text}"`;
            if (Array.isArray(a.path) && a.path.length) detail += ` · in ${JSON.stringify(a.path)}`;
            const row = h("div.row", big(text));
            if (Array.isArray(a.span) && a.span.length === 2) {
                out.span = { start: Number(a.span[0]), end: Number(a.span[1]), mark };
                row.append(h("span.swatch", { class: `m${mark}`, title: "marked in the text below" }));
            }
            el.append(row, h("div.muted", detail));
            break;
        }
        case "box": {
            if (!a.box) {
                el.append(big("not found"));
                break;
            }
            el.append(big(`found: ${pct(a.found)} · confidence ${pct(a.confidence)}`), h("div.muted", boxText(a.box)));
            out.boxes.push({ ...a.box, mark, thick: true, label: "" });
            break;
        }
        case "boxes": {
            const list = a.boxes || [];
            const count = Math.round(Number(a.count));
            el.append(big(a.at_least ? `at least ${count} (as many as asked for)` : `${count} found`));
            list.forEach((m, k) => {
                el.append(h("div.muted", `${k + 1}. found ${pct(m.found)}, confidence ${pct(m.confidence)}`));
                if (m.box) out.boxes.push({ ...m.box, mark, label: `${k + 1} · ${pct(m.confidence)}` });
            });
            break;
        }
        default:
            el.append(h("pre", JSON.stringify(a, null, 2)));
    }
    return out;
}

function boxText(b) {
    return `top ${pct(b.top)} · bottom ${pct(b.bottom)} · left ${pct(b.left)} · right ${pct(b.right)}`;
}

/* markedText is text with spans marked, each in its colour. Spans count
 * characters (code points), as the model's do. */
export function markedText(text, spans) {
    const chars = Array.from(text);
    const at = new Array(chars.length).fill(-1);
    for (const sp of spans) for (let i = Math.max(0, sp.start); i < Math.min(chars.length, sp.end); i++) at[i] = sp.mark;
    const el = h("pre.source");
    let i = 0;
    while (i < chars.length) {
        let j = i;
        while (j < chars.length && at[j] === at[i]) j++;
        const piece = chars.slice(i, j).join("");
        el.append(at[i] >= 0 ? h("mark", { class: `m${at[i]}` }, piece) : document.createTextNode(piece));
        i = j;
    }
    return el;
}

/* Results is an answer panel: Visual, JSON and Answers (-a). picture is
 * where the boxes go (an object with show(boxes)), or null. */
export class Results {
    constructor({ buttons = [], empty = "Answers appear here." } = {}) {
        this.meta = h("div.meta.muted");
        this.visual = h("div.visual", h("div.empty.muted", empty));
        this.jsonBox = h("pre.code");
        this.linesBox = h("pre.code");
        this.t = tabs(
            [
                { name: "Visual", content: this.visual },
                { name: "JSON", content: this.jsonBox },
                { name: "Answers (-a)", content: this.linesBox, tip: "As dcide -a prints them: a line an answer" },
            ],
            { small: true },
        );
        this.el = h("section.results", h("div.row", this.meta, h("span.grow"), buttons), this.t.el);
        this.res = null;
    }

    clear(note = "") {
        this.res = null;
        this.meta.textContent = "";
        fill(this.visual, note ? h("div.empty.muted", note) : null);
        this.jsonBox.textContent = "";
        this.linesBox.textContent = "";
    }

    message(text, error = false) {
        this.res = null;
        fill(this.visual, h(error ? "div.empty.error" : "div.empty.muted", { style: { whiteSpace: "pre-line" } }, text));
    }

    /* show draws res (the API's answer) for the questions schema (a Map);
     * picture is a viewer to draw boxes on, placed above the cards. */
    show(res, schema, { title = "", threshold = 0.5, picture = null, onSegment = null } = {}) {
        this.res = res;
        let meta = `${res.input_tokens} tokens · ${Number(res.seconds).toFixed(2)} s · ${res.device}`;
        if (res.segments) meta = `${res.segments} segments · ${meta}`;
        if (title) meta = `${title} · ${meta}`;
        if (res.fallback) meta += ` · ${res.fallback}`;
        this.meta.textContent = meta;
        this.jsonBox.textContent = JSON.stringify(envelope(res), null, 2);
        this.linesBox.textContent = (res.lines || []).join("\n");
        const cards = [];
        const boxes = [];
        const spans = [];
        res.names.forEach((name, i) => {
            const mark = i % MARKS;
            const a = res.answers[name];
            const q = schema instanceof Map ? schema.get(name) : null;
            const body = answerBody(a, q, threshold, mark);
            boxes.push(...body.boxes);
            if (body.span) spans.push(body.span);
            const card = h("div.card.acard", h("h4", name), q instanceof Map && q.get("instructions") ? h("div.muted", q.get("instructions")) : null, body.el);
            if (Array.isArray(a?.segments) && a.segments.length > 1) card.append(timeline(a, a.segments, threshold, onSegment));
            cards.push(card);
        });
        const parts = [];
        if (picture) {
            picture.boxes(boxes);
            parts.push(picture.el);
        }
        parts.push(...cards);
        if (spans.length && res.state_text) parts.push(h("h4.muted", "What the model read, with what each answer points at"), markedText(res.state_text, spans));
        fill(this.visual, parts);
        this.t.select("Visual");
    }

    copyJSON() {
        return copy(this.jsonBox.textContent);
    }

    copyLines() {
        return copy(this.linesBox.textContent);
    }
}
