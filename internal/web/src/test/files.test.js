import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { cleanPath, dropped, kindOf, matches, namedInputs, namesOf, pickedItems, takeFolder } from "../js/files.js";

const item = (path, text = "x") => ({ path, load: async () => new File([text], path.split("/").pop()) });
const PNG = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0, 1, 0xff]);

describe("the files of a folder", () => {
    test("patterns are as the command line's", () => {
        // The cases of internal/files/folder_test.go.
        const src = readFileSync(new URL("../../../files/folder_test.go", import.meta.url), "utf8");
        const cases = [...src.matchAll(/^\t\t\{"([^"]*)", "([^"]*)", (true|false)\},$/gm)];
        expect(cases.length).toBeGreaterThan(15);
        for (const [, pat, rel, want] of cases) expect([pat, rel, matches(pat, rel)]).toEqual([pat, rel, want === "true"]);
        expect(matches("a[0-9].c", "a5.c")).toBe(true);
        expect(matches("a[^0-9].c", "a5.c")).toBe(false);
        expect(matches("a+(b).c", "a+(b).c")).toBe(true);
    });

    test("texts, but none of other people's code", async () => {
        const all = [item("src/b.c"), item("a.c"), item("node_modules/x/i.js"), item("src/vendor/v.go"), item(".git/config"), item("empty.c", ""), item("logo.png", PNG), item("tool", PNG), item(".gitignore")];
        const got = await takeFolder(all);
        expect(got.files.map((f) => f.path)).toEqual([".gitignore", "a.c", "src/b.c"]);
        expect(got.note).toBe("1 empty, 1 not text, 1 of pictures, sound, video or documents");
        const some = await takeFolder(all, ["*.c", "*.png", "!src"]);
        expect(some.files.map((f) => f.path)).toEqual(["a.c", "logo.png"]);
        expect((await takeFolder([item("logo.png", PNG)])).files.length).toBe(1);
    });

    test("a long text cut inside a letter is a text", async () => {
        expect(await kindOf(new File([`a${"é".repeat(40000)}`], "a.txt"), "a.txt")).toBe("");
        expect(await kindOf(new File(["a\0b"], "a.ts"), "a.ts")).toBe("not text");
    });

    test("a folder dropped is read whole, in every batch", async () => {
        const file = (name) => ({ name, isDirectory: false, file: (ok) => ok(new File(["x"], name)) });
        const dir = (name, ...kids) => ({ name, isDirectory: true, createReader: () => ({ readEntries: (ok) => ok(kids.splice(0, 1)) }) });
        const data = { items: [dir("repo", file("a.c"), dir("src", file("b.c"), file("c.c")), dir("node_modules", file("x.js"))), file("note.txt")].map((e) => ({ webkitGetAsEntry: () => e })) };
        const got = await dropped(data);
        expect(got.files.map((f) => f.name)).toEqual(["note.txt"]);
        expect(got.folders.map((f) => [f.name, f.items.map((i) => i.path)])).toEqual([["repo", ["a.c", "src/b.c", "src/c.c"]]]);
    });
});

describe("the files a flow names", () => {
    const keep = async (file, name) => `${name}:${await file.text()}`;

    test("by path, so two of one name are two", async () => {
        const items = [item("flows/src/a/u.c", "1"), item("flows/src/b/u.c", "2"), item("flows/x.tests.json"), item("other/z.c", "3")];
        const got = await namedInputs(items, "flows", [{ path: "src/a/u.c" }, { path: "./src/b/u.c" }, { path: "z.c" }, { path: "u.c" }, { text: "hi" }], [], keep);
        expect(got.inputs.map((i) => [i.name, i.path, i.blob])).toEqual([["src/a/u.c", "src/a/u.c", "u.c:1"], ["src/b/u.c", "src/b/u.c", "u.c:2"], ["z.c", "z.c", "z.c:3"], ["text", undefined, undefined]]);
        expect(got.missing).toEqual(["u.c"]);
    });

    test("a folder gives the files the flow wants", async () => {
        const got = await namedInputs([item("repo/src/a.c"), item("repo/test/t.c"), item("repo/README.md")], "", [{ path: "repo" }], ["*.c", "!test"], keep);
        expect(got.inputs.map((i) => i.name)).toEqual(["repo/src/a.c"]);
        expect((await namedInputs([item("repo/README.md")], "", [{ path: "repo" }], ["*.c"], keep)).missing).toEqual(["repo"]);
    });

    test("paths and names", () => {
        expect(cleanPath("a/b", "../c/./d")).toBe("a/c/d");
        const f = new File(["x"], "a.c");
        Object.defineProperty(f, "webkitRelativePath", { value: "repo/src/a.c" });
        expect(pickedItems([f, new File(["x"], "b.c")]).map((i) => i.path)).toEqual(["src/a.c", "b.c"]);
        expect(namesOf(["a", "b"])).toBe("a, b");
        expect(namesOf(Array.from({ length: 9 }, (_, i) => String(i)))).toBe("0, 1, 2, 3, 4 and 4 more");
    });
});
