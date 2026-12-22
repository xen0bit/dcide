/* Small helpers for building the page without a framework. Everything is
 * built with createElement and textContent, never innerHTML, so no text a
 * model, a file or a flow holds is ever read as markup. */

const SVG_NS = "http://www.w3.org/2000/svg";

/* h builds an element: h("div.card#id", {onclick, title, ...}, children...).
 * Attributes starting with "on" are listeners; class, dataset and style
 * objects are set as such; false, null and undefined children are left out. */
export function h(spec, attrs, ...children) {
    return build(document.createElement.bind(document), spec, attrs, children);
}

/* s is h for SVG elements. */
export function s(spec, attrs, ...children) {
    return build((tag) => document.createElementNS(SVG_NS, tag), spec, attrs, children, true);
}

function build(create, spec, attrs, children, svg = false) {
    const m = /^([a-z0-9-]+)?((?:[.#][\w-]+)*)$/i.exec(spec);
    const el = create((m && m[1]) || "div");
    if (m && m[2]) {
        for (const part of m[2].match(/[.#][\w-]+/g)) {
            if (part[0] === ".") el.classList.add(part.slice(1));
            else el.id = part.slice(1);
        }
    }
    if (attrs && (typeof attrs !== "object" || attrs instanceof Node || Array.isArray(attrs))) {
        children.unshift(attrs);
        attrs = null;
    }
    for (const [k, v] of Object.entries(attrs || {})) {
        if (v === undefined || v === null || v === false) continue;
        if (k.startsWith("on") && typeof v === "function") el.addEventListener(k.slice(2).toLowerCase(), v);
        else if (k === "class") String(v).split(/\s+/).filter(Boolean).forEach((c) => el.classList.add(c));
        else if (k === "style" && typeof v === "object") Object.assign(el.style, v);
        else if (k === "dataset") Object.assign(el.dataset, v);
        else if (!svg && k in el && typeof v !== "string") el[k] = v;
        else if (!svg && (k === "value" || k === "checked" || k === "disabled" || k === "selected")) el[k] = v;
        else el.setAttribute(k, v === true ? "" : String(v));
    }
    append(el, children);
    return el;
}

function append(el, children) {
    for (const c of children.flat(Infinity)) {
        if (c === undefined || c === null || c === false) continue;
        el.append(c instanceof Node ? c : document.createTextNode(String(c)));
    }
}

/* clear empties an element, then appends children. */
export function fill(el, ...children) {
    el.replaceChildren();
    append(el, children);
    return el;
}

/* select is a <select> of options: strings, or [value, label] pairs. */
export function select(options, value, attrs = {}) {
    const el = h("select", attrs);
    for (const o of options) {
        const [v, label] = Array.isArray(o) ? o : [o, o];
        el.append(h("option", { value: v, selected: v === value }, label));
    }
    if (value !== undefined && value !== null) el.value = value;
    return el;
}

/* field is a labelled control in a form row. */
export function field(label, control, tip) {
    return h("label.field", { title: tip }, h("span.label", label), control);
}

export function button(text, onclick, attrs = {}) {
    return h("button", { type: "button", onclick, ...attrs }, text);
}

/* download saves text or a Blob as a file. */
export function download(name, data, type = "application/octet-stream") {
    const blob = data instanceof Blob ? data : new Blob([data], { type });
    const url = URL.createObjectURL(blob);
    const a = h("a", { href: url, download: name });
    document.body.append(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 10_000);
}

/* copy puts text on the clipboard. */
export async function copy(text) {
    try {
        await navigator.clipboard.writeText(text);
        return true;
    } catch {
        const t = h("textarea", { value: text });
        document.body.append(t);
        t.select();
        const ok = document.execCommand("copy");
        t.remove();
        return ok;
    }
}

/* pickFiles opens the file chooser. */
export function pickFiles({ multiple = true, accept = "", directory = false } = {}) {
    return new Promise((resolve) => {
        const input = h("input", { type: "file", multiple, accept: accept || undefined });
        if (directory) input.webkitdirectory = true;
        input.addEventListener("change", () => resolve([...input.files]));
        input.addEventListener("cancel", () => resolve([]));
        input.click();
    });
}

/* modal shows a dialog; it resolves with what close is called with (null
 * when dismissed). build gets close and returns the dialog's content. */
export function modal(title, build, { wide = false } = {}) {
    return new Promise((resolve) => {
        const dlg = h("dialog.modal", { class: wide ? "wide" : "" });
        let done = false;
        const close = (v = null) => {
            if (done) return;
            done = true;
            dlg.close();
            dlg.remove();
            resolve(v);
        };
        dlg.addEventListener("cancel", (e) => {
            e.preventDefault();
            close(null);
        });
        dlg.append(h("header", h("h2", title), button("×", () => close(null), { class: "icon", title: "Close (Esc)" })));
        dlg.append(h("div.body", build(close)));
        document.body.append(dlg);
        dlg.showModal();
    });
}

/* ask is a one-line prompt in a dialog. */
export function prompt(title, label, value = "") {
    return modal(title, (close) => {
        const input = h("input", { type: "text", value });
        const form = h("form", {
            onsubmit: (e) => {
                e.preventDefault();
                close(input.value);
            },
        }, field(label, input), h("div.buttons", h("button.accent", { type: "submit" }, "OK"), button("Cancel", () => close(null))));
        setTimeout(() => input.select(), 0);
        return form;
    });
}

/* confirm asks yes or no in a dialog. */
export function confirmDialog(title, text, yes = "OK") {
    return modal(title, (close) => [
        h("p", text),
        h("div.buttons", button(yes, () => close(true), { class: "accent" }), button("Cancel", () => close(false))),
    ]);
}

/* pct is a probability as a percentage. */
export function pct(p) {
    return `${Math.round(100 * (Number(p) || 0))}%`;
}

/* short is a number in a few digits. */
export function short(v) {
    v = Number(v);
    if (!Number.isFinite(v)) return String(v);
    if (Number.isInteger(v) && Math.abs(v) < 1e15) return String(v);
    return String(Number(v.toPrecision(4)));
}

export function humanBytes(n) {
    if (n >= 1 << 30) return `${(n / (1 << 30)).toFixed(1)} GB`;
    if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
    if (n >= 1 << 10) return `${Math.round(n / (1 << 10))} kB`;
    return `${n} B`;
}

export function seconds(t) {
    return `${Number(t).toFixed(1)}s`;
}

export function when(iso) {
    const d = new Date(iso);
    return Number.isNaN(d.getTime()) ? "" : d.toLocaleString();
}

/* debounce calls f once things have been quiet for ms. */
export function debounce(f, ms) {
    let t;
    return (...args) => {
        clearTimeout(t);
        t = setTimeout(() => f(...args), ms);
    };
}

/* tabs is a strip of tabs over panes; it returns {el, select(name)}. */
export function tabs(items, { onselect, small = false } = {}) {
    const strip = h("div.tabstrip", { role: "tablist", class: small ? "small" : "" });
    const panes = h("div.tabpanes");
    const byName = new Map();
    let current = null;
    const pick = (name) => {
        for (const [n, it] of byName) {
            const on = n === name;
            it.tab.classList.toggle("on", on);
            it.tab.setAttribute("aria-selected", on ? "true" : "false");
            it.pane.hidden = !on;
        }
        current = name;
        if (onselect) onselect(name);
    };
    for (const it of items) {
        const tab = h("button.tab", { type: "button", role: "tab", onclick: () => pick(it.name), title: it.tip }, it.label || it.name);
        const pane = h("div.tabpane", { role: "tabpanel" }, it.content);
        byName.set(it.name, { tab, pane });
        strip.append(tab);
        panes.append(pane);
    }
    pick(items[0].name);
    return { el: h("div.tabs", strip, panes), strip, select: pick, current: () => current, tab: (n) => byName.get(n)?.tab };
}
