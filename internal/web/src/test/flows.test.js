import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { buildCond, defaultCond, exprLines, matchTest, parseExprLines, parseSetLines, setLines, testsFor } from "../js/flows/conds.js";
import { branchLabel, clone, condLabel, forServer, itemName, parseFlow, ports, refs, varNames } from "../js/flows/model.js";
import { names } from "../js/flows/family.js";
import { stringify } from "../js/ojson.js";

test("an item is named by its file, its lines, and its characters when a line is cut", () => {
    expect(itemName({ item: { file: "a.c" } })).toBe("a.c");
    expect(itemName({ item: { file: "a.c", window: [4, 7] } })).toBe("a.c:4-7");
    expect(itemName({ item: { file: "m.js", window: [1, 1], chars: [1, 3000] } })).toBe("m.js:1-1 (characters 1-3000)");
});

const dir = new URL("../../../flow/examples/review-code/", import.meta.url).pathname;

describe("collections and expressions", () => {
    test("the page keeps every field of a flow", () => {
        for (const name of ["review-code", "scan", "verify"]) {
            const text = readFileSync(`${dir}${name}.flow.json`, "utf8");
            expect(JSON.parse(stringify(forServer(clone(parseFlow(text)))))).toEqual(JSON.parse(text));
        }
        const repo = readFileSync(`${dir}../review-repo/review-repo.flow.json`, "utf8");
        expect(JSON.parse(stringify(forServer(clone(parseFlow(repo)))))).toEqual(JSON.parse(repo));
        expect(varNames(parseFlow(repo))).toEqual(["raw", "suspects", "findings"]);
        const all = { id: "e", kind: "each", over: "inputs", as: "f", with: { a: "1" }, collect: "c", on_error: "skip", flow: "x.flow.json", let: { b: "2" }, branches: [{ when: [{ expr: "true", not: true }, { ref: "scan", answered: false }], to: "z" }] };
        expect(JSON.parse(stringify(forServer(parseFlow(JSON.stringify({ name: "n", start: "s", params: ["p"], result: "1", nodes: [all] }))))).nodes[0]).toEqual(all);
    });

    test("refs, ports and sub-flows of an each node", () => {
        const f = parseFlow(readFileSync(`${dir}review-code.flow.json`, "utf8"));
        expect(names(f)).toEqual(["scan.flow.json", "verify.flow.json"]);
        expect(varNames(f)).toEqual(["raw", "unique", "checked", "findings"]);
        const rs = refs(f, f.nodes.find((n) => n.id === "route"));
        for (const ref of ["scan.failed", "vars.findings", "scan", ""]) expect(rs.some((r) => r.ref === ref)).toBe(true);
        const own = refs(f, f.nodes.find((n) => n.id === "scan"));
        expect(own.slice(0, 3).map((r) => r.ref)).toEqual(["count", "failed", "collected"]);
        const n = { id: "e", kind: "each", branches: [{ when: [{ ref: "failed", above: 0 }], to: "a" }], next: "b" };
        expect(ports(n).map((p) => p.label)).toEqual(["failed above 0", "otherwise"]);
    });

    test("conditions on nodes and expressions", () => {
        expect(condLabel({ ref: "scan", answered: true })).toBe("scan answered");
        expect(branchLabel({ when: [{ expr: "len(vars.x) > 0" }, { expr: "a", not: true }] })).toBe("len(vars.x) > 0 and not (a)");
        expect(testsFor("ran").map((_, i) => matchTest(buildCond("scan", "ran", i, ""), "ran").index)).toEqual([0, 1]);
        expect(matchTest({ ref: "q", answered: true, above: 1 }, "noul")).toBe(null);
        expect(matchTest({ expr: "true" }, "var")).toBe(null);
        expect(defaultCond({ type: "expr", ref: "" })).toEqual({ expr: "true" });
    });

    test("lines of expressions", () => {
        const n = parseSetLines('a = 1\nb += 2\nc := vars.a == 1 ? "x" : "y"\nd = x := y');
        expect(n).toEqual({ set: { a: 1, d: "x := y" }, add: { b: 2 }, let: { c: 'vars.a == 1 ? "x" : "y"' } });
        expect(parseSetLines(setLines(n))).toEqual(n);
        expect(() => parseSetLines("c :=")).toThrow("line 1");
        expect(parseExprLines(exprLines({ a: "b == 2", c: "1" }))).toEqual({ a: "b == 2", c: "1" });
        expect(parseExprLines(" \n")).toBe(undefined);
        expect(() => parseExprLines("a == 2")).toThrow("line 1");
    });
});
