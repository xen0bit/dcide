import { describe, expect, test } from "bun:test";

import { segmentBar } from "../js/answers.js";
import { answerOf, eachRecords, groupRuns, namesFiles, readBy, textClash } from "../js/flows/each.js";

const ask = (id, inputs) => ({ id, kind: "ask", inputs });
const run = (ending, p, answers) => ({ ending, steps: [{ node: "read", kind: "ask", answers, prob: p }, { node: ending, kind: "end" }] });

describe("which files a run reads", () => {
    test("a run a file, the text with each", () => {
        const got = eachRecords([{ name: "a.txt", path: "a.txt", blob: "1" }, { name: "b.txt", path: "b.txt", blob: "2" }, { name: "text", text: "hi" }]);
        expect(got.map((r) => r.map((i) => i.name))).toEqual([["a.txt", "text"], ["b.txt", "text"]]);
        expect(got[0][0].item).toBe(true);
        expect(got[0][1].item).toBeUndefined();
    });

    test("item names the file of a run over each", () => {
        expect(readBy({ name: "a.txt", item: true }, ["Item"])).toBe(true);
        expect(readBy({ name: "a.txt" }, ["item"])).toBe(false);
        expect(readBy({ name: "a.txt" }, ["A.txt"])).toBe(true);
        expect(readBy({ name: "a.txt" }, undefined)).toBe(true);
    });

    test("a flow naming its files reads them together", () => {
        expect(namesFiles({ nodes: [ask("x", ["photo.png"])] })).toBe(true);
        expect(namesFiles({ nodes: [{ kind: "each", over: "inputs" }] })).toBe(true);
        expect(namesFiles({ nodes: [ask("x", ["item"]), ask("y", ["text"]), ask("z")] })).toBe(false);
    });

    test("two texts in one question", () => {
        const two = [{ name: "a.txt" }, { name: "b.txt" }];
        expect(textClash({ nodes: [ask("x")] }, two)).toBe("x");
        expect(textClash({ nodes: [ask("x", ["a.txt"]), ask("y", ["b.txt"])] }, two)).toBe("");
        expect(textClash({ nodes: [ask("x", ["item"]), ask("y", ["text"])] }, [{ name: "a.txt", item: true }, { name: "text" }])).toBe("");
    });
});

describe("the chart's groups", () => {
    const items = [
        { name: "a", run: run("queue", 0.9, { spam: { type: "noul", noul: 0.1 } }) },
        { name: "b", run: run("refund", 0.7, { spam: { type: "noul", noul: 0.8 } }) },
        { name: "c", run: { ending: "", error: "bad file", steps: [] } },
        { name: "d", run: null, error: "not sent" },
        { name: "e", run: run("refund", undefined, {}) },
        { name: "f", run: { stopped: true, error: "canceled", steps: [] } },
    ];

    test("by ending, in the flow's order, failures last", () => {
        const g = groupRuns(items, ["refund", "queue"]);
        expect(g.map((x) => [x.name, x.bars.map((b) => b.index)])).toEqual([["refund", [1, 4]], ["queue", [0]], ["stopped", [5]], ["failed", [2, 3]]]);
        expect(g[0].bars.map((b) => [b.v, b.strong])).toEqual([[0.7, true], [1, false]]);
    });

    test("by a question's answer", () => {
        const g = groupRuns(items, ["yes", "no"], { node: "read", name: "spam" });
        expect(g.map((x) => [x.name, x.bars.length])).toEqual([["yes", 1], ["no", 1], ["not asked", 4]]);
        expect(g[1].bars[0]).toMatchObject({ v: 0.1, strong: false });
    });

    test("scores sort as numbers", () => {
        const s = (n) => ({ name: String(n), run: run("x", 1, { q: { type: "score", score: n, legend: Object.fromEntries([...Array(12).keys()].map((i) => [i, ""])) } }) });
        expect(groupRuns([s(10), s(2)], [], { node: "read", name: "q" }).map((x) => x.name)).toEqual(["2", "10"]);
    });

    test("a node asked twice shows its last answer", () => {
        const r = { steps: [{ node: "n", answers: { q: { type: "noul", noul: 0 } } }, { node: "n", answers: { q: { type: "noul", noul: 1 } } }] };
        expect(answerOf(r, "n", "q").noul).toBe(1);
    });
});

test("segmentBar reads each type", () => {
    expect(segmentBar({ choice: "b", confidence: 0.6 }, "choice", { choice: "a" })).toEqual({ v: 0.6, strong: false, label: "b" });
    expect(segmentBar({ choices: [] }, "choice")).toEqual({ v: 0.08, strong: false, label: "" });
    expect(segmentBar({ score: 3 }, "score", { levels: 4 })).toEqual({ v: 0.75, strong: true, label: "3" });
    expect(segmentBar({ found: 0.9, number: 12 }, "number")).toEqual({ v: 0.9, strong: true, label: "12" });
});
