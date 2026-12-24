import { describe, expect, test } from "bun:test";
import { checkSaved, clock, exportRows, folderFiles, globMatch, ofFiles, progressText, tsvEscape } from "../js/formats.js";
import { parse, stringify, toPlain, fromPlain } from "../js/ojson.js";
import { optionLines, parseOptionLines, parseSchema, schemaText, specsToSchema, newSpec, kindOf } from "../js/questions.js";
import { buildCond, defaultCond, matchTest, parseSetLines, setLines, testsFor } from "../js/flows/conds.js";
import { branchLabel, condLabel, fileText, forServer, normFlow, parseFlow, ports, refs } from "../js/flows/model.js";
import { names } from "../js/flows/family.js";

describe("ojson", () => {
    test("keeps keys that look like numbers in their order", () => {
        const v = parse('{"b": 1, "2": 2, "1": {"z": true, "a": null}}');
        expect([...v.keys()]).toEqual(["b", "2", "1"]);
        expect([...v.get("1").keys()]).toEqual(["z", "a"]);
        expect(stringify(v)).toBe('{"b": 1, "2": 2, "1": {"z": true, "a": null}}');
    });

    test("reads every kind of value", () => {
        const v = parse(' [1, -2.5e3, "a\\"b\\u00e9", true, false, null, [], {}] ');
        expect(v).toEqual([1, -2500, 'a"bé', true, false, null, [], new Map()]);
    });

    test("refuses what is not JSON", () => {
        for (const bad of ["{", '{"a" 1}', "[1,]", "tru", '{"a": 1} x', "'a'"]) expect(() => parse(bad)).toThrow();
    });

    test("indents the outer level only", () => {
        const v = parse('{"q1": {"type": "noul"}, "q2": {"type": "score", "criteria": ["a", "b"]}}');
        expect(stringify(v, 1)).toBe('{\n  "q1": {"type": "noul"},\n  "q2": {"type": "score", "criteria": ["a", "b"]}\n}');
    });

    test("plain objects leave undefined out", () => {
        expect(stringify({ a: 1, b: undefined, c: [undefined] })).toBe('{"a": 1, "c": [null]}');
    });

    test("toPlain and fromPlain go back and forth", () => {
        const v = parse('{"x": [{"y": 1}], "z": "w"}');
        expect(toPlain(v)).toEqual({ x: [{ y: 1 }], z: "w" });
        expect(stringify(fromPlain(toPlain(v)))).toBe(stringify(v));
    });
});

describe("questions", () => {
    test("a schema read and written again is the same text", () => {
        const text = '{\n  "refund": {"type": "noul", "instructions": "Refund?", "criteria": {"true": "asks for money back", "false": "does not"}},\n  "topic": {"type": "choice", "instructions": "Topic", "criteria": {"2": "second", "1": null}, "multiple": true},\n  "urgency": {"type": "score", "instructions": "How urgent", "criteria": ["low", "high"]},\n  "amount": {"type": "number", "instructions": "Amount", "unit": "EUR"},\n  "guess": {"type": "number", "instructions": "Guess", "range": [0, 10], "step": 0.5},\n  "items": {"type": "boxes", "instructions": "Items", "max": 3}\n}';
        expect(schemaText(specsToSchema(parseSchema(text)))).toBe(text);
    });

    test("unnamed questions are named by their place", () => {
        const s = [newSpec("noul"), { ...newSpec("score"), name: "level" }, newSpec("text")];
        expect([...specsToSchema(s).keys()]).toEqual(["q1", "level", "q3"]);
    });

    test("an estimate is a number with a range", () => {
        const s = newSpec("estimate");
        expect(s.type).toBe("number");
        expect(kindOf(s)).toBe("estimate");
    });

    test("takes a request with questions in it", () => {
        expect(parseSchema('{"questions": {"a": {"type": "noul"}}}').map((s) => s.name)).toEqual(["a"]);
    });

    test("refuses questions that are not an object", () => {
        expect(() => parseSchema("[1]")).toThrow();
        expect(() => parseSchema('{"a": 1}')).toThrow();
    });

    test("option lines", () => {
        const o = parseOptionLines("billing: money things\n\n shipping \nother:");
        expect(o).toEqual([["billing", "money things"], ["shipping", null], ["other", null]]);
        expect(optionLines(o)).toBe("billing: money things\nshipping\nother");
    });
});

describe("conditions", () => {
    test("every test builds a condition it then recognises", () => {
        const values = { noul: [], choice: ["a", "b"], score: ["low", "mid", "high"], number: [], estimate: [], text: [], date: [], box: [], boxes: [], ending: ["x"], var: [] };
        for (const [type, vals] of Object.entries(values)) {
            testsFor(type).forEach((t, i) => {
                const val = t.value === "number" ? "3" : t.value === "pick" ? vals[1] ?? vals[0] ?? "v" : t.value === "text" ? "word" : "";
                const c = buildCond("r", type, i, val, vals);
                expect(c).not.toBeNull();
                const m = matchTest(c, type, vals);
                expect(m).not.toBeNull();
                expect(testsFor(type)[m.index].label).toBe(t.label);
                if (t.value) expect(m.value).toBe(val);
            });
        }
    });

    test("a score at least a level is above the level below it", () => {
        expect(buildCond("u", "score", 1, "mid", ["low", "mid", "high"])).toEqual({ ref: "u", above: 0.5 });
        expect(buildCond("u", "score", 2, "mid", ["low", "mid", "high"])).toEqual({ ref: "u", below: 1.5 });
    });

    test("a number not typed yet builds nothing", () => {
        expect(buildCond("n", "number", 0, "", [])).toBeNull();
        expect(buildCond("n", "number", 0, "x", [])).toBeNull();
    });

    test("a condition written by hand is kept as it is", () => {
        expect(matchTest({ ref: "a", above: 1, below: 2 }, "number", [])).toBeNull();
    });

    test("the first condition on a reference", () => {
        expect(defaultCond({ ref: "topic", type: "choice", values: ["billing", "other"] })).toEqual({ ref: "topic", is: "billing" });
        expect(defaultCond({ ref: "amount", type: "number", values: [] })).toEqual({ ref: "amount", above: 0 });
        expect(defaultCond({ ref: "ok", type: "noul", values: ["yes", "no"] })).toEqual({ ref: "ok", is: "yes" });
    });

    test("a set node's lines", () => {
        const n = { set: { flag: true, who: "ann", n: 2, note: 'say "hi"' }, add: { count: 1.5 } };
        const text = setLines(n);
        expect(text).toBe('flag = true\nn = 2\nnote = "say \\"hi\\""\nwho = ann\ncount += 1.5');
        expect(parseSetLines(text)).toEqual({ set: { flag: true, n: 2, note: 'say "hi"', who: "ann" }, add: { count: 1.5 } });
        expect(() => parseSetLines("x += many")).toThrow();
        expect(() => parseSetLines("just words")).toThrow();
        expect(parseSetLines("  \n")).toEqual({ set: undefined, add: undefined });
    });
});

const triage = `{
  "name": "triage",
  "start": "start",
  "nodes": [
    {"id": "start", "kind": "start", "next": "read"},
    {"id": "read", "kind": "ask", "x": 200, "questions": {"spam": {"type": "noul", "instructions": "Spam?"}, "topic": {"type": "choice", "instructions": "Topic", "criteria": {"2": null, "1": null}}},
     "branches": [{"when": [{"ref": "spam", "is": "yes"}], "to": "ignore"}, {"when": [{"ref": "topic", "is": "2"}, {"ref": "vars.n", "above": 1, "not": true}], "to": "count"}], "next": "done"},
    {"id": "count", "kind": "set", "add": {"n": 1}, "next": "done"},
    {"id": "sub", "kind": "flow", "flow": "other/helper.flow.json", "next": "done"},
    {"id": "ignore", "kind": "end", "ending": "ignore"},
    {"id": "done", "kind": "end", "ending": "done"}
  ],
  "inputs": [{"path": "emails/a.txt", "blob": "abc"}]
}`;

describe("flows", () => {
    test("a flow read and written keeps its questions' order", () => {
        const f = parseFlow(triage);
        expect([...f.nodes[1].questions.get("topic").get("criteria").keys()]).toEqual(["2", "1"]);
        const text = fileText(f);
        expect(text).toContain('"criteria": {"2": null, "1": null}');
        expect(text).not.toContain('"blob"');
        expect(stringify(forServer(f, { keepBlobs: true }))).toContain('"blob": "abc"');
        expect(fileText(parseFlow(text))).toBe(text);
    });

    test("ports are the branches, then otherwise", () => {
        const f = parseFlow(triage);
        expect(ports(f.nodes[1]).map((p) => [p.index, p.label, p.to])).toEqual([
            [0, "spam is yes", "ignore"],
            [1, "topic is 2 and not (vars.n above 1)", "count"],
            [-1, "otherwise", "done"],
        ]);
        expect(ports(f.nodes[0]).map((p) => p.label)).toEqual(["next"]);
        expect(ports(f.nodes[4])).toEqual([]);
    });

    test("labels match the server's", () => {
        expect(condLabel({ ref: "a", found: false })).toBe("a not found");
        expect(condLabel({ ref: "a", above: 1, below: 3 })).toBe("a above 1, below 3");
        expect(branchLabel({ when: [] })).toBe("always");
    });

    test("what conditions can test", () => {
        const f = parseFlow(triage);
        const r = refs(f, f.nodes[1]).map((x) => x.ref);
        expect(r).toEqual(["spam", "topic", "sub.ending", "vars.n", "count", "sub", ""]);
        const rule = refs(f, { id: "x", kind: "rule" }).map((x) => x.ref);
        expect(rule).toEqual(["read.spam", "read.topic", "sub.ending", "vars.n", "read", "count", "sub", ""]);
        expect(refs(f, f.nodes[1])[1].values).toEqual(["2", "1"]);
    });

    test("sub-flows by file name", () => {
        expect(names(parseFlow(triage)).map((n) => n.split("/").pop())).toEqual(["helper.flow.json"]);
    });

    test("a flow as the server sends it, plain", () => {
        const f = normFlow(JSON.parse(triage));
        expect(f.nodes[1].questions instanceof Map).toBe(true);
        expect(f.nodes[1].branches[1].when[1]).toEqual({ ref: "vars.n", above: 1, not: true });
    });
});

describe("batch exports", () => {
    const rows = [
        { shown: "a.txt", scalars: ["0.9", "billing"], marked: true, record: { input: "a.txt", answers: {} } },
        { shown: "tab\there\nnew", scalars: ["0.1", "x\\y"], marked: false, record: { input: "b" } },
        { shown: "c", error: "boom", record: { input: "c", error: "boom" } },
    ];
    test("as dcide --each writes them", () => {
        expect(exportRows(rows, "jsonl")).toBe('{"input":"a.txt","answers":{}}\n{"input":"b"}\n{"input":"c","error":"boom"}\n');
        expect(exportRows(rows, "tsv")).toBe("a.txt\t0.9\tbilling\ntab\\there\\nnew\t0.1\tx\\\\y\n");
        expect(exportRows(rows, "matches")).toBe("a.txt\n");
        expect(() => exportRows(rows, "xml")).toThrow();
    });
    test("tsv escapes as session.TSVEscape", () => {
        expect(tsvEscape("a\\b\tc\nd\re")).toBe("a\\\\b\\tc\\nd\\re");
    });
    test("which files of a folder", () => {
        expect(globMatch("A.JPG", "*.jpg, *.png")).toBe(true);
        expect(globMatch("a.gif", "*.jpg *.png")).toBe(false);
        expect(globMatch("x", "")).toBe(true);
        expect(globMatch("a+b.txt", "a+?.txt")).toBe(true);
        const files = [
            { name: "a.jpg", webkitRelativePath: "top/a.jpg" },
            { name: "b.jpg", webkitRelativePath: "top/in/b.jpg" },
            { name: "c.txt", webkitRelativePath: "top/c.txt" },
        ];
        expect(folderFiles(files, "*.jpg", false).map((f) => f.name)).toEqual(["a.jpg"]);
        expect(folderFiles(files, "*.jpg", true).map((f) => f.name)).toEqual(["a.jpg", "b.jpg"]);
    });
});

describe("saved asks", () => {
    test("takes what the window saves", () => {
        expect(() => checkSaved(parse('{"dcide": 1, "kind": "ask", "questions": {"a": {"type": "noul"}}}'))).not.toThrow();
        expect(() => checkSaved(parse('{"dcide": 1, "kind": "batch", "questions": {"a": {"type": "noul"}}, "batch": {"source": "lines"}}'))).not.toThrow();
    });
    test("refuses what it cannot open", () => {
        for (const bad of ["[]", '{"kind": "ask"}', '{"dcide": 2, "kind": "ask", "questions": {"a": {}}}', '{"dcide": 1, "kind": "flow", "questions": {"a": {}}}', '{"dcide": 1, "kind": "ask", "questions": {}}', '{"dcide": 1, "kind": "batch", "questions": {"a": {}}}']) {
            expect(() => checkSaved(parse(bad))).toThrow();
        }
    });
});

describe("files as dcide writes them", () => {
    test("a flow file a node a line", () => {
        const f = parseFlow('{"name": "x", "start": "s", "nodes": [{"id": "s", "kind": "start", "next": "e"}, {"id": "e", "kind": "end", "ending": "e"}]}');
        expect(fileText(f)).toBe('{\n  "name": "x",\n  "start": "s",\n  "nodes": [\n    {"id": "s", "kind": "start", "next": "e"},\n    {"id": "e", "kind": "end", "ending": "e"}\n  ]\n}\n');
    });
});

describe("progress", () => {
    test("clock writes m:ss and h:mm:ss", () => {
        expect(clock(0)).toBe("0:00");
        expect(clock(59.6)).toBe("1:00");
        expect(clock(125)).toBe("2:05");
        expect(clock(3725)).toBe("1:02:05");
        expect(clock(-3)).toBe("0:00");
    });

    test("progressText reads as Snapshot.Line does", () => {
        expect(progressText({ levels: [{ unit: "segment", done: 2, total: 12, label: "24–36 s" }], stage: "thinking", elapsed: 41, eta: 80 })).toBe("segment 3/12 (24–36 s) · thinking · 0:41 · ~1:20 left");
        expect(progressText({ levels: [{ unit: "step", done: 2, label: "classify" }, { unit: "ask", done: 0, total: 1 }], elapsed: 2, eta: 6, scope: "step" })).toBe("step 3 (classify) · ask 1/1 · 0:02 · ~0:06 left in this step");
        expect(progressText({ levels: [{ unit: "row", done: 3, total: 3 }], elapsed: 9, eta: 0 })).toBe("row 3/3 · 0:09 · ~0:00 left");
        expect(progressText({ stage: "loading the model", elapsed: 3, eta: -1 })).toBe("loading the model · 0:03");
    });

    test("ofFiles is a file's progress as part of them all", () => {
        const p = { levels: [{ unit: "step", done: 1 }], elapsed: 1, fraction: 0.5, eta: 1, done: true };
        const all = ofFiles(p, { done: 1, total: 4, label: "b.txt" }, 6);
        expect(all.fraction).toBe(0.375);
        expect(all.done).toBeUndefined();
        expect(progressText(all)).toBe("file 2/4 (b.txt) · step 2 · 0:06 · ~0:10 left");
        expect(ofFiles({ fraction: -1 }, { done: 0, total: 4 }, 0)).toMatchObject({ fraction: 0, eta: -1 });
    });
});
