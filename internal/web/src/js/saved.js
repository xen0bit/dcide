/* Saved asks and batches: the Ask tab's questions, inputs and options (and
 * the Batch tab's setup), as a .dcide file the window opens too, or kept
 * in this browser with the files they name. */

import { app, error, info, status, warn } from "./app.js";
import { button, download, fill, h, modal, pickFiles, prompt, when } from "./dom.js";
import { parse, stringify } from "./ojson.js";
import * as store from "./store.js";
import { checkSaved, SAVED_EXT } from "./formats.js";

export { checkSaved };
const EXT = SAVED_EXT;

/* current is the Ask tab (and Batch tab's setup, for a batch) as saved. */
export function current(kind) {
    const s = app.views.ask.saved();
    if (kind === "batch") {
        s.set("kind", "batch");
        s.set("batch", app.views.batch.setup());
    }
    return s;
}

/* blobsOf keeps the files a saved ask names, by name. */
async function blobsOf(kind) {
    const out = {};
    for (const f of app.views.ask.inputs.files) out[f.name] = await store.putBlob(f.file, f.name);
    if (kind === "batch" && app.views.batch.source.value === "files") for (const f of app.views.batch.files) out[f.name] = await store.putBlob(f, f.name);
    return out;
}

export function saveFile(kind) {
    try {
        const s = current(kind);
        download(`${kind === "batch" ? "batch" : "ask"}${EXT}`, stringify(s, 2) + "\n", "application/json");
        if (app.views.ask.inputs.files.length) info("a saved file names its files by their names: keep them beside it to open it in the window");
    } catch (e) {
        error(`save: ${e.message}`);
    }
}

export async function keep(kind) {
    let s;
    try {
        s = current(kind);
    } catch (e) {
        return error(`keep: ${e.message}`);
    }
    const name = await prompt(`Keep the ${kind} in this browser`, "Name", kind === "batch" ? "my batch" : "my ask");
    if (!name?.trim()) return;
    await store.put("saved", name.trim(), { name: name.trim(), kind, text: stringify(s), blobs: Object.entries(await blobsOf(kind)).map(([n, blob]) => ({ name: n, blob })), saved: new Date().toISOString() });
    status(`Kept ${name.trim()} in this browser`);
}

/* apply opens a saved ask or batch; blobs are its files' hashes, by name. */
export async function apply(s, blobs) {
    checkSaved(s);
    const missing = await app.views.ask.apply(s, blobs);
    if (s.get("kind") === "batch") {
        missing.push(...(await app.views.batch.apply(s.get("batch"), blobs)));
        app.select("Batch");
    } else app.select("Ask");
    if (missing.length) warn(`not found: ${missing.join(", ")}`);
}

export async function openFiles() {
    const files = await pickFiles();
    const f = files.find((x) => x.name.endsWith(EXT)) || files.find((x) => x.name.endsWith(".json"));
    if (!f) return;
    try {
        const s = parse(await f.text());
        const blobs = {};
        for (const x of files) if (x !== f) blobs[x.name] = await store.putBlob(x, x.name);
        await apply(s, blobs);
        status(`Opened ${f.name}`);
    } catch (e) {
        error(`open ${f.name}: ${e.message}`);
    }
}

export async function openKept() {
    const list = (await store.all("saved")).sort((a, b) => (a.saved < b.saved ? 1 : -1));
    const pick = await modal("Kept in this browser", (close) => {
        const body = h("div.keptlist");
        const draw = () => fill(body, list.length ? list.map((r, i) => h("div.row", h("span.name", r.name), h("span.muted.small", `${r.kind} · ${when(r.saved)}`), h("span.grow"),
            button("Open", () => close(r), { class: "accent small" }),
            button("Download", () => download(`${r.name}${EXT}`, stringify(parse(r.text), 2) + "\n", "application/json"), { class: "small" }),
            button("Remove", async () => {
                await store.del("saved", r.name);
                await store.removeUnusedBlobs();
                list.splice(i, 1);
                draw();
            }, { class: "small" }))) : h("p.muted", "Nothing kept yet: File ▸ Keep the ask keeps one here."));
        draw();
        return body;
    }, { wide: true });
    if (!pick) return;
    try {
        await apply(parse(pick.text), Object.fromEntries((pick.blobs || []).map((b) => [b.name, b.blob])));
        status(`Opened ${pick.name}`);
    } catch (e) {
        error(`open ${pick.name}: ${e.message}`);
    }
}
