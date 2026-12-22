import { describe, expect, test } from "bun:test";

import { Feed, filters, matches, outcome, readLine, resultOf, sentence } from "../js/agent/feed.js";

const S = { id: "s", agent: "Claude Code", connected: true };
const Q = '{"zeta":{"type":"noul","instructions":"Z?"},"2":{"type":"choice","criteria":{"b":"","a":""}}}';
const line = (o) => readLine(typeof o === "string" ? o : JSON.stringify(o));
const start = (id, extra = "") => line(`{"update":{"call":"${id}","start":{"id":"${id}","tool":"ask_each","session":${JSON.stringify(S)},"started":"2026-01-01T00:00:00Z","state":"running","questions":${Q},"inputs":[{"name":"a.png","held":true},{"name":"b.png","held":true}],"items":[{"i":0,"name":"a.png","state":"waiting","inputs":[0]},{"i":1,"name":"b.png","state":"waiting","inputs":[1]}]${extra}}}}`);
const snap = (feed, calls = [], dropped = 0) => line({ snapshot: { feed, calls, sessions: [S], dropped } });
const up = (call, u) => line({ update: { call, ...u } });

describe("the feed", () => {
    test("updates make new calls, and leave those shown", () => {
        const f = new Feed();
        f.apply(snap("one"));
        const began = f.apply(start("c"));
        expect(began.id).toBe("c");
        expect([...began.questions.keys()]).toEqual(["zeta", "2"]); // as asked, not as JavaScript orders keys
        expect(sentence(began)).toBe("Asking 2 questions of 2 files · 0 done");
        f.apply(up("c", { stage: "loading the model" }));
        expect(sentence(f.call("c"))).toBe("Asking 2 questions of 2 files · 0 done · loading the model");
        f.apply(up("c", { item: { i: 0, state: "done", answers: { zeta: { type: "noul", noul: 0.9 }, 2: { type: "choice", choice: "a" } } } }));
        f.apply(up("c", { item: { i: 1, state: "failed", error: "bad file" } }));
        f.apply(up("c", { end: { state: "done", seconds: 1 } }));
        const c = f.call("c");
        expect(began.items[0].state).toBe("waiting");
        expect(c.items[0].name).toBe("a.png");
        expect(sentence(c)).toBe("Asked 2 questions of 2 files · done · 1 failed");
        expect(outcome(c)).toBe("done");
        expect(resultOf(c, c.items[0], () => "").names).toEqual(["zeta", "2"]);
        const fs = filters(c).map((x) => x[0]);
        expect(fs.length).toBe(6);
        expect(c.items.map((it) => fs.map((x) => matches(it, x)))).toEqual([
            [true, false, true, false, false, true],
            [true, true, false, false, false, false],
        ]);
        f.apply(up("c", { gone: true }));
        expect(f.calls).toEqual([]);
        expect(f.apply(up("nobody", { end: { state: "done" } }))).toBe(null);
        expect(f.apply(line("{}"))).toBe(null);
    });

    test("a server started again keeps what was seen", () => {
        const f = new Feed();
        f.apply(snap("one"));
        f.apply(start("c"));
        f.apply(snap("two", []));
        expect(f.calls.map((c) => [c.id, c.state, c.items[0].state])).toEqual([["c", "cancelled", "cancelled"]]);
        expect(f.kept.has("c")).toBe(true);
        f.apply(snap("two", [])); // cleared
        expect(f.calls).toEqual([]);
    });

    test("coming back says what was missed", () => {
        const f = new Feed();
        const c = { id: "a", tool: "flow_check", session: S, state: "done", flows: [{ name: "x" }] };
        f.apply(snap("one", [c]));
        expect(f.missed).toBe(0);
        f.apply(snap("one", [c, { ...c, id: "b" }], 3));
        expect(f.missed).toBe(1);
        expect(f.dropped).toBe(3);
    });
});

describe("flows", () => {
    const flow = { name: "f", start: "s", nodes: [{ id: "s", kind: "start", next: "e" }, { id: "e", kind: "end", ending: "ok" }] };
    const call = (id, tool, doc, items = [], state = "done") => ({ id, tool, session: S, state, inputs: [{ name: "text", text: "x" }], flows: [doc], items });

    test("a run, step by step", () => {
        const f = new Feed();
        f.apply(snap("one", [call("r", "flow_run", { name: "f", flow, subflows: { "sub.flow.json": flow } }, [{ i: 0, state: "running", inputs: [0] }], "running")]));
        f.apply(up("r", { step: { i: 0, step: { node: "s", next: "e" } } }));
        expect(sentence(f.call("r"))).toBe("Running f on a text · at e");
        f.apply(up("r", { item: { i: 0, state: "done", ending: "ok" } }));
        f.apply(up("r", { end: { state: "done" } }));
        expect(sentence(f.call("r"))).toBe("Ran f on a text · ok");
        expect(f.call("r").items[0].steps.length).toBe(1);
        expect(f.call("r").flows[0].subflows.get("sub.flow.json").nodes.length).toBe(2);
    });

    test("each in its latest version, with its last run and tests", () => {
        const f = new Feed();
        const broken = { name: "f", flow, issues: [{ message: "no" }] };
        f.apply(snap("one", [
            call("1", "flow_run", { name: "f", flow }, [{ i: 0, state: "done", ending: "ok", inputs: [0] }]),
            call("2", "flow_test", { name: "g", key: "k", saved: true, flow }, [{ i: 0, state: "done", pass: true }, { i: 1, state: "done" }]),
            call("3", "flow_check", broken),
            call("4", "flow_check", { name: "bad.flow.json", key: "z", error: "not a flow" }),
        ]));
        expect(f.flows().map((u) => [u.doc.name, u.call.id, u.ran?.call.id, u.tested?.call.id])).toEqual([["bad.flow.json", "4", undefined, undefined], ["f", "3", "1", undefined], ["g", "2", "2", "2"]]);
        expect(f.calls.map(outcome)).toEqual(["done", "failed", "failed", "failed"]);
        expect(f.calls.map(sentence)).toEqual(["Ran f on a text · ok", "Tested g · 1 of 2 passed", "Checked f · would not run", "Checked bad.flow.json · would not run"]);
    });
});
