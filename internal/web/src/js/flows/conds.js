/* Conditions in words, as the window's branch editor offers them: a test
 * for each type of value ("is yes", "is at least", "is found"), each
 * building a condition from a value and recognising one. */

const plain = (c) => c.above == null && c.below == null && c.found == null;

function isTest(label, not, value) {
    return {
        label, value,
        build: (val) => (String(val).trim() ? { is: String(val).trim(), not: not || undefined } : null),
        match: (c) => (c.is && !!c.not === not && plain(c) ? c.is : null),
    };
}

function fixedIs(label, is) {
    return {
        label, value: "",
        build: () => ({ is }),
        match: (c) => (String(c.is || "").toLowerCase() === is && !c.not && plain(c) ? "" : null),
    };
}

function numTest(label, above) {
    return {
        label, value: "number",
        build: (val) => {
            const t = String(val).trim();
            const f = Number(t);
            if (t === "" || !Number.isFinite(f)) return null;
            return above ? { above: f } : { below: f };
        },
        match: (c) => {
            if (c.is || c.not || c.found != null) return null;
            if (above && c.above != null && c.below == null) return String(c.above);
            if (!above && c.below != null && c.above == null) return String(c.below);
            return null;
        },
    };
}

function foundTest(label, found) {
    return {
        label, value: "",
        build: () => ({ found }),
        match: (c) => (c.found === found && !c.is && c.above == null && c.below == null && !c.not ? "" : null),
    };
}

function answeredTest(label, answered) {
    return { label, value: "", build: () => ({ answered }), match: (c) => (c.answered === answered && !c.not ? "" : null) };
}

function levelTest(label, atLeast) {
    return {
        label, value: "pick",
        build: (val, levels) => {
            const i = levels.indexOf(val);
            if (i < 0) return null;
            return atLeast ? { above: i - 0.5 } : { below: i + 0.5 };
        },
        match: (c, levels) => {
            if (c.is || c.not || c.found != null) return null;
            if (atLeast && c.above != null && c.below == null) {
                const i = Math.max(0, Math.round(c.above + 0.5));
                if (i < levels.length && i - 0.5 === c.above) return levels[i];
            }
            if (!atLeast && c.below != null && c.above == null) {
                const i = Math.round(c.below - 0.5);
                if (i >= 0 && i < levels.length && i + 0.5 === c.below) return levels[i];
            }
            return null;
        },
    };
}

function truthyTest(label) {
    return {
        label, value: "",
        build: () => ({}),
        match: (c) => (!c.is && !c.not && plain(c) ? "" : null),
    };
}

/* testsFor are the tests a value of a type takes. */
export function testsFor(type) {
    switch (type) {
        case "noul":
            return [fixedIs("is yes", "yes"), fixedIs("is no", "no"), numTest("has yes above", true), numTest("has yes below", false)];
        case "choice":
        case "ending":
            return [isTest("is", false, "pick"), isTest("is not", true, "pick")];
        case "score":
            return [isTest("is", false, "pick"), levelTest("is at least", true), levelTest("is at most", false)];
        case "number":
            return [numTest("is above", true), numTest("is below", false), foundTest("is found", true), foundTest("is not found", false)];
        case "count":
        case "estimate":
            return [numTest("is above", true), numTest("is below", false)];
        case "text":
        case "date":
            return [isTest("is", false, "text"), foundTest("is found", true), foundTest("is not found", false)];
        case "box":
            return [foundTest("is found", true), foundTest("is not found", false)];
        case "boxes":
            return [numTest("count above", true), numTest("count below", false), foundTest("are found", true), foundTest("none found", false)];
        case "var":
            return [isTest("is", false, "text"), isTest("is not", true, "text"), numTest("is above", true), numTest("is below", false), truthyTest("is set"), foundTest("is not set", false)];
        case "ran":
            return [answeredTest("was reached", true), answeredTest("was not reached", false)];
    }
    return [];
}

/* matchTest is the test (its index) and value a condition reads as, or
 * null when it was written in a way the form has no words for. */
export function matchTest(c, type, values = []) {
    if (c.expr || (c.answered != null && type !== "ran")) return null;
    const ts = testsFor(type);
    for (let i = 0; i < ts.length; i++) {
        const v = ts[i].match(c, values);
        if (v !== null) return { index: i, value: v };
    }
    return null;
}

/* buildCond is test t of type with value val, for ref; null when val does
 * not read (not a number yet). */
export function buildCond(ref, type, t, val, values = []) {
    const test = testsFor(type)[t];
    if (!test) return { ref };
    const c = test.build(val, values);
    if (!c) return null;
    for (const k of Object.keys(c)) if (c[k] === undefined) delete c[k];
    return { ref, ...c };
}

/* defaultCond is a first condition on ref r: its type's first test. */
export function defaultCond(r) {
    if (!r) return { ref: "" };
    if (r.type === "expr") return { expr: "true" };
    const ts = testsFor(r.type);
    if (!ts.length) return { ref: r.ref };
    let val = r.values?.[0] ?? "";
    if (ts[0].value === "number") val = "0";
    return buildCond(r.ref, r.type, 0, val, r.values) || { ref: r.ref };
}

/* setLines are a set node's variables, a line each, as the window shows
 * them: name = value sets one, name += number adds to one, name :=
 * expression works one out. */
export function setLines(n) {
    const lines = [];
    for (const k of Object.keys(n.set || {}).sort()) {
        const v = n.set[k];
        lines.push(`${k} = ${typeof v === "string" && !/["\n]/.test(v) ? v : JSON.stringify(v)}`);
    }
    for (const k of Object.keys(n.add || {}).sort()) lines.push(`${k} += ${n.add[k]}`);
    for (const k of Object.keys(n.let || {}).sort()) lines.push(`${k} := ${n.let[k]}`);
    return lines.join("\n");
}

export function parseSetLines(text) {
    const set = {}, add = {}, lets = {};
    text.split("\n").forEach((line, i) => {
        line = line.trim();
        if (!line) return;
        const l = line.match(/^(\w*)\s*:=\s*(.*)$/);
        if (l) {
            if (!l[1] || !l[2]) throw new Error(`line ${i + 1}: write name := expression`);
            lets[l[1]] = l[2];
            return;
        }
        const p = /^\w*\s*\+=/.test(line) ? line.indexOf("+=") : -1;
        if (p >= 0) {
            const v = line.slice(p + 2).trim();
            const f = Number(v);
            if (v === "" || !Number.isFinite(f)) throw new Error(`line ${i + 1}: += adds a number, not "${v}"`);
            add[line.slice(0, p).trim()] = f;
            return;
        }
        const e = line.indexOf("=");
        if (e < 0) throw new Error(`line ${i + 1}: write name = value, or name += number`);
        const v = line.slice(e + 1).trim();
        let x;
        try {
            x = JSON.parse(v);
        } catch {
            x = v;
        }
        set[line.slice(0, e).trim()] = x;
    });
    return { set: Object.keys(set).length ? set : undefined, add: Object.keys(add).length ? add : undefined, let: Object.keys(lets).length ? lets : undefined };
}

/* exprLines are named expressions, a line each: name = expression. */
export const exprLines = (o) => Object.keys(o || {}).sort().map((k) => `${k} = ${o[k]}`).join("\n");

export function parseExprLines(text) {
    const out = {};
    text.split("\n").forEach((line, i) => {
        if (!line.trim()) return;
        const m = line.trim().match(/^(\w+)\s*:?=(?!=)\s*(.+)$/);
        if (!m) throw new Error(`line ${i + 1}: write name = expression`);
        out[m[1]] = m[2];
    });
    return Object.keys(out).length ? out : undefined;
}
