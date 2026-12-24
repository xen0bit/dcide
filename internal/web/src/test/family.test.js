import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { holder, namedInputs } from "../js/files.js";
import { embed, find, give, missing, names, testsFor, tops } from "../js/flows/family.js";
import { clone, fileText, normFlow, parseFlow, testsOf } from "../js/flows/model.js";

const dir = new URL("../../../flow/examples/", import.meta.url).pathname;

/* runs is a flow whose nodes run others, by name. */
const runs = (name, ...subs) => normFlow({ name, start: "s", nodes: [{ id: "s", kind: "start" }, ...subs.map((flow, i) => ({ id: `n${i}`, kind: "flow", flow }))] });

const files = (o) => Object.entries(o).map(([path, flow]) => ({ path, flow }));

/* reach is every flow that running f runs, in order, as nested names. */
function reach(chain) {
    return [chain[0].name, ...names(chain[0]).map((n) => reach(find(chain, n).chain))];
}

describe("families of flows", () => {
    test("a flow takes in those it runs, and those they do", () => {
        const fs = files({ "top.flow.json": runs("t", "s.flow.json", "v.flow.json"), "s.flow.json": runs("s", "h.flow.json"), "v.flow.json": runs("v", "h.flow.json"), "h.flow.json": runs("h"), "other.flow.json": runs("o") });
        const f = embed(fs[0].flow, fs[0].path, fs);
        expect(Object.keys(f.subflows).sort()).toEqual(["h.flow.json", "s.flow.json", "v.flow.json"]);
        expect(missing(f)).toEqual([]);
        expect(reach([parseFlow(fileText(f))])).toEqual(["t", ["s", ["h"]], ["v", ["h"]]]);
        expect(clone(f)).toEqual(f);
    });

    test("files of one name each go to the flow that means them", () => {
        const fs = files({ "top.flow.json": runs("t", "lib/s.flow.json", "x.flow.json"), "x.flow.json": runs("x"), "lib/s.flow.json": runs("s", "x.flow.json"), "lib/x.flow.json": runs("y") });
        expect(reach([embed(fs[0].flow, fs[0].path, fs)])).toEqual(["t", ["s", ["y"]], ["x"]]);
    });

    test("flows that run each other end", () => {
        const fs = files({ "a.flow.json": runs("a", "b.flow.json"), "b.flow.json": runs("b", "a.flow.json") });
        expect(tops(fs).length).toBe(2);
        expect(missing(embed(fs[0].flow, fs[0].path, fs))).toEqual([]);
    });

    test("what is not there is named, and taken when it is given", async () => {
        const f = runs("t", "lib/s.flow.json", "v.flow.json");
        expect(missing(f)).toEqual(["lib/s.flow.json", "v.flow.json"]);
        embed(f, "", files({ "s.flow.json": runs("s", "h.flow.json") }));
        expect(missing(f)).toEqual(["h.flow.json", "v.flow.json"]);
        await give(f, (n) => (n === "v.flow.json" ? runs("v") : null));
        expect(missing(f)).toEqual(["h.flow.json"]);
        await give(f, (n) => runs(n));
        expect(missing(f)).toEqual([]);
    });

    test("a folder's flows are those no other runs", () => {
        const fs = files({ "advisory.flow.json": runs("advisory"), "review.flow.json": runs("review"), "repo.flow.json": runs("repo", "review.flow.json", "verify.flow.json"), "verify.flow.json": runs("verify") });
        expect(tops(fs).map((x) => x.flow.name)).toEqual(["advisory", "repo"]);
        const sets = [{ path: "a.tests.json", suite: { flow: "repo.flow.json" } }, { path: "review.tests.json", suite: { flow: "review.flow.json" } }];
        expect(testsFor(sets, "repo.flow.json").path).toBe("a.tests.json");
        expect(testsFor(sets, "verify.flow.json")).toBe(null);
    });

    test("the bundled example is whole, and is written with its files in it", async () => {
        const text = readFileSync(`${dir}review-repo-bundle/review-repo-bundle.flow.json`, "utf8");
        const f = parseFlow(text);
        expect(missing(f)).toEqual([]);
        expect(testsOf(text).length).toBe(3);
        const kept = new Map();
        const { inputs, missing: lost } = await namedInputs([], "", f.inputs, f.files, async (file) => (kept.set(file.name, file), file.name));
        expect(lost).toEqual([]);
        expect(inputs[0].name).toBe("repo/src/net/greet.c");
        expect(await kept.get("greet.c").text()).toBe(readFileSync(`${dir}review-repo/repo/src/net/greet.c`, "utf8"));
        const { hold, left } = holder(async (blob) => kept.get(blob));
        expect(await hold(inputs)).toEqual(f.inputs.map((i) => ({ name: i.name, kind: i.kind, data: i.data })));
        expect(left).toEqual([]);
    });
});
