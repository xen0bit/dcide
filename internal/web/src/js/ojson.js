/* JSON with its objects' order kept. JavaScript objects put keys that look
 * like numbers first ("2" before "b"), and a question's options or a
 * schema's questions may well be called 1, 2, 3: their order is part of
 * what is asked. Objects here are Maps. */

export function parse(text) {
    let i = 0;
    const ws = () => {
        while (i < text.length && " \t\n\r".includes(text[i])) i++;
    };
    const fail = (what) => {
        const line = text.slice(0, i).split("\n").length;
        throw new SyntaxError(`${what} at line ${line}`);
    };
    const value = () => {
        ws();
        const c = text[i];
        if (c === "{") {
            i++;
            const m = new Map();
            ws();
            if (text[i] === "}") {
                i++;
                return m;
            }
            for (;;) {
                ws();
                if (text[i] !== '"') fail("expected a name in quotes");
                const k = str();
                ws();
                if (text[i] !== ":") fail("expected :");
                i++;
                m.set(k, value());
                ws();
                if (text[i] === ",") {
                    i++;
                    continue;
                }
                if (text[i] === "}") {
                    i++;
                    return m;
                }
                fail("expected , or }");
            }
        }
        if (c === "[") {
            i++;
            const a = [];
            ws();
            if (text[i] === "]") {
                i++;
                return a;
            }
            for (;;) {
                a.push(value());
                ws();
                if (text[i] === ",") {
                    i++;
                    continue;
                }
                if (text[i] === "]") {
                    i++;
                    return a;
                }
                fail("expected , or ]");
            }
        }
        if (c === '"') return str();
        const m = /^(?:-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?|true|false|null)/.exec(text.slice(i, i + 400));
        if (!m) fail(i >= text.length ? "unexpected end" : `unexpected ${JSON.stringify(c)}`);
        i += m[0].length;
        return JSON.parse(m[0]);
    };
    const str = () => {
        const start = i;
        i++;
        while (i < text.length && text[i] !== '"') i += text[i] === "\\" ? 2 : 1;
        if (i >= text.length) fail("unterminated string");
        i++;
        return JSON.parse(text.slice(start, i));
    };
    const v = value();
    ws();
    if (i < text.length) fail("unexpected text after the value");
    return v;
}

/* stringify writes Maps as objects, in order; indent is how many outer
 * levels are written a member a line (two spaces deep each), so a schema
 * reads a question a line. */
export function stringify(v, indent = 0, depth = 0) {
    if (v instanceof Map) {
        if (v.size === 0) return "{}";
        const parts = [...v].map(([k, x]) => `${JSON.stringify(k)}: ${stringify(x, indent, depth + 1)}`);
        return depth < indent ? `{\n${parts.map((p) => "  ".repeat(depth + 1) + p).join(",\n")}\n${"  ".repeat(depth)}}` : `{${parts.join(", ")}}`;
    }
    if (Array.isArray(v)) {
        const items = v.map((x) => stringify(x, indent, depth + 1));
        const objects = v.length > 0 && v.every((x) => x instanceof Map || (x && typeof x === "object" && !Array.isArray(x)));
        if (objects && depth < indent) return `[\n${items.map((x) => "  ".repeat(depth + 1) + x).join(",\n")}\n${"  ".repeat(depth)}]`;
        return `[${items.join(", ")}]`;
    }
    if (v && typeof v === "object") return stringify(new Map(Object.entries(v).filter(([, x]) => x !== undefined)), indent, depth);
    return JSON.stringify(v === undefined ? null : v);
}

/* toPlain is a parsed value with Maps as plain objects (order aside). */
export function toPlain(v) {
    if (v instanceof Map) return Object.fromEntries([...v].map(([k, x]) => [k, toPlain(x)]));
    if (Array.isArray(v)) return v.map(toPlain);
    return v;
}

/* fromPlain is a plain value with objects as Maps, in their key order. */
export function fromPlain(v) {
    if (Array.isArray(v)) return v.map(fromPlain);
    if (v && typeof v === "object" && !(v instanceof Map)) return new Map(Object.entries(v).map(([k, x]) => [k, fromPlain(x)]));
    return v;
}

/* raw is JSON text the server sends inside a request without parsing it
 * again: requests carry Maps through stringify. */
export function rawJSON(v) {
    return stringify(v);
}
