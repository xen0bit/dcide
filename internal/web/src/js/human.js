/* "I answer": the person at the page answers the questions instead of the
 * model, in a dialog, to try every branch of a flow or to answer what no
 * model can. Answers come out in the model's shape, as the window's
 * dialog makes them. */

import { button, field, h, modal, select } from "./dom.js";

const WHOLE = () => ({ top: 0, bottom: 1, left: 0, right: 1 });

function form(name, q, cur) {
    const type = q.get("type");
    const crit = q.get("criteria");
    const text = q.get("instructions") || name;
    const kindWord = type === "number" && Array.isArray(q.get("range")) ? "estimate" : type;
    const box = h("fieldset.answerq", h("legend", `${name} · ${kindWord}`), h("div", text));
    let read;
    switch (type) {
        case "noul": {
            const p = typeof cur?.noul === "number" ? cur.noul : 1;
            const yn = select(["yes", "no"], p < 0.5 ? "no" : "yes");
            const sure = h("input.small", { type: "text", value: String(Math.round(Math.max(p, 1 - p) * 100) / 100), title: "how sure, from 0.5 to 1: branches that test the probability of yes read it" });
            box.append(h("div.row", yn, h("span.muted", "how sure"), sure));
            read = () => {
                let v = Number(sure.value);
                if (!(v >= 0 && v <= 1)) throw new Error("how sure is a number from 0.5 to 1");
                v = Math.max(v, 1 - v);
                return { type: "noul", noul: yn.value === "no" ? 1 - v : v };
            };
            break;
        }
        case "choice": {
            const names = crit instanceof Map ? [...crit.keys()] : [];
            if (q.get("multiple")) {
                const picked = new Set(cur?.choices || []);
                const boxes = names.map((n) => h("input", { type: "checkbox", checked: picked.has(n) }));
                box.append(h("div.row.wrap", names.map((n, i) => h("label.inline", boxes[i], ` ${n}`))));
                read = () => {
                    const choices = [], probabilities = {};
                    names.forEach((n, i) => {
                        probabilities[n] = boxes[i].checked ? 1 : 0;
                        if (boxes[i].checked) choices.push(n);
                    });
                    return { type: "choice", choices, probabilities };
                };
                break;
            }
            const pick = select(names, cur?.choice ?? names[0]);
            box.append(pick);
            read = () => {
                const probabilities = Object.fromEntries(names.map((n) => [n, n === pick.value ? 1 : 0]));
                return { type: "choice", choice: pick.value, confidence: 1, probabilities };
            };
            break;
        }
        case "score": {
            const levels = Array.isArray(crit) ? crit.map(String) : [];
            const cl = typeof cur?.score === "number" ? levels[Math.round(cur.score)] : levels[0];
            const pick = select(levels, cl);
            box.append(pick);
            read = () => {
                const level = Math.max(0, levels.indexOf(pick.value));
                const probabilities = {}, legend = {};
                levels.forEach((l, i) => {
                    legend[i] = l;
                    probabilities[i] = i === level ? 1 : 0;
                });
                return { type: "score", score: level, confidence: 1, probabilities, legend };
            };
            break;
        }
        case "number":
        case "text":
        case "date": {
            const v = cur?.[type];
            const e = h("input", { type: "text", value: v == null ? "" : String(v) });
            let hint = type === "date" ? "as YYYY-MM-DD; empty: not found" : "empty: not found";
            if (q.get("unit")) hint = `${q.get("unit")}; ${hint}`;
            box.append(h("div.row", e, h("span.muted", hint)));
            read = () => {
                const t = e.value.trim();
                if (!t) return { type, found: 0 };
                if (type === "number") {
                    const n = Number(t);
                    if (!Number.isFinite(n)) throw new Error(`"${t}" is not a number`);
                    return { type, number: n, found: 1 };
                }
                return { type, [type]: t, found: 1 };
            };
            break;
        }
        case "box": {
            const found = h("input", { type: "checkbox", checked: !cur || cur.box != null });
            box.append(h("label.inline", found, " found (the box is the whole picture)"));
            read = () => (found.checked ? { type: "box", box: WHOLE(), found: 1, confidence: 1 } : { type: "box", box: null, found: 0, confidence: 0 });
            break;
        }
        case "boxes": {
            const n = h("input.small", { type: "number", min: 0, max: 99, value: String(cur?.boxes?.length || 0) });
            box.append(h("label.inline", "how many ", n));
            read = () => {
                const k = Math.max(0, Math.round(Number(n.value) || 0));
                return { type: "boxes", boxes: Array.from({ length: k }, WHOLE), count: k };
            };
            break;
        }
        default:
            box.append(h("div.muted", "dcide has no form for this type"));
            read = () => ({ type });
    }
    return { el: box, read };
}

/* answerDialog asks for answers to the questions of schema (a Map of name
 * to question), prefilled from current (by name), showing about (what the
 * inputs say). It resolves with the answers as a Map in the questions'
 * order, or null when closed. */
export function answerDialog(title, note, schema, { current = {}, about = "" } = {}) {
    return modal(
        title,
        (close) => {
            const fields = [...schema].map(([name, q]) => [name, form(name, q, current[name])]);
            const err = h("div.error");
            return [
                h("p.muted", note),
                about ? h("pre.source.about", about) : null,
                fields.map(([, f]) => f.el),
                err,
                h(
                    "div.buttons",
                    button("Answer", () => {
                        const out = new Map();
                        for (const [name, f] of fields) {
                            try {
                                out.set(name, f.read());
                            } catch (e) {
                                err.textContent = `${name}: ${e.message}`;
                                return;
                            }
                        }
                        close(out);
                    }, { class: "accent" }),
                    button("Cancel", () => close(null)),
                ),
            ];
        },
        { wide: true },
    );
}

/* scalar is an answer as one value, as `dcide -a` prints it (for answers
 * given here, which no server wrote). */
export function scalar(a) {
    switch (a?.type) {
        case "noul":
            return String(a.noul);
        case "choice":
            return a.choices ? a.choices.join(",") : a.choice ?? "";
        case "score":
            return String(a.score);
        case "number":
        case "text":
        case "date":
            return a[a.type] == null ? "" : String(a[a.type]);
        default:
            return JSON.stringify(a);
    }
}

export { field };
