/* The flows a flow runs: kept in it, under subflows, so that they are
 * saved, downloaded and run together. A name that a node gives is looked
 * up in the flow it is in, then in those that one is in, as
 * internal/flow/scope.go does. Nothing here touches the page. */

import { cleanPath } from "../files.js";
import { clone, EXT, runsFlow } from "./model.js";

const baseOf = (name) => name.replace(/\\/g, "/").split("/").pop();
export const flowName = (file) => baseOf(file).replace(/\.flow\.json$|\.json$/, "");

/* names are the flows f's own nodes run, each once. */
export const names = (f) => [...new Set(f.nodes.filter((n) => runsFlow(n.kind) && n.flow).map((n) => n.flow))];

/* find is the flow called name in chain: the flow whose node names it,
 * then the ones that is in, outwards. It gives that flow's own chain too. */
export function find(chain, name) {
    for (let i = 0; i < chain.length; i++) {
        const f = chain[i].subflows && Object.hasOwn(chain[i].subflows, name) ? chain[i].subflows[name] : null;
        if (f) return { flow: f, owner: chain[i], chain: [f, ...chain.slice(i)] };
    }
    return null;
}

/* missing are the names nothing in the flow answers to: of files, or of
 * flows kept in the browser. chain is the flow, and what it is in. */
export function missing(...chain) {
    const out = new Set(), seen = new Set();
    const walk = (c) => {
        if (seen.has(c[0])) return;
        seen.add(c[0]);
        for (const name of names(c[0])) {
            const got = find(c, name);
            if (got) walk(got.chain);
            else out.add(name);
        }
    };
    walk(chain);
    return [...out];
}

/* give puts into f the flows that it is missing, and those they are, as
 * get(name) has them (null: not there). */
export async function give(f, get) {
    const no = new Set();
    for (;;) {
        const want = missing(f).filter((n) => !no.has(n));
        if (!want.length) return f;
        for (const name of want) {
            const sub = await get(name);
            if (sub) f.subflows = { ...f.subflows, [name]: bare(sub) };
            else no.add(name);
        }
    }
}

/* bare is a copy of a flow to put in another: its samples stay behind. */
function bare(f) {
    const out = clone(f);
    out.inputs = [];
    return out;
}

/* fileFor is the file that a flow at path from means by name: by its path,
 * else the only one of that name. */
function fileFor(files, from, name) {
    const at = cleanPath(from.split("/").slice(0, -1).join("/"), name.replace(/\\/g, "/"));
    const hit = files.find((x) => x.path === at);
    if (hit) return hit;
    const called = files.filter((x) => baseOf(x.path) === baseOf(name));
    return called.length === 1 ? called[0] : null;
}

/* embed puts into f, the flow at path, the ones of files ({path, flow})
 * that it runs, and that those run. Two files of one name each go where
 * the flow that means it looks first, as Flow.Bundle does. */
export function embed(f, path, files) {
    const from = new Map(), done = new Set();
    const mark = (x, at) => {
        from.set(x, at);
        for (const s of Object.values(x.subflows || {})) mark(s, at);
    };
    mark(f, path);
    const walk = (chain) => {
        const me = chain[0];
        if (done.has(me)) return;
        done.add(me);
        const runs = [];
        for (const name of names(me)) {
            let got = find(chain, name);
            const file = fileFor(files, from.get(me), name);
            if (file && (!got || (from.get(got.flow) !== file.path && from.get(got.flow) !== from.get(me)))) {
                const sub = bare(file.flow);
                mark(sub, file.path);
                const owner = got ? me : f;
                owner.subflows = { ...owner.subflows, [name]: sub };
                got = find(chain, name);
            }
            if (got) runs.push(got.chain);
        }
        runs.forEach(walk);
    };
    walk([f]);
    return f;
}

/* tops are the files ({path, flow}) that no other one runs: the flows a
 * folder is for. When each is run by another, they all are. */
export function tops(files) {
    const run = new Set();
    for (const x of files) {
        for (const name of names(x.flow)) {
            const sub = find([x.flow], name) ? null : fileFor(files, x.path, name);
            if (sub && sub !== x) run.add(sub);
        }
    }
    const out = files.filter((x) => !run.has(x));
    return out.length ? out : files;
}

/* testsFor is the test set among sets ({path, suite}) of the flow at path:
 * the one that names it, else NAME.tests.json beside it. */
export function testsFor(sets, path) {
    const names = (x) => cleanPath(x.path.split("/").slice(0, -1).join("/"), (x.suite.flow || "").replace(/\\/g, "/"));
    const own = path.slice(0, -EXT.length) + ".tests.json";
    return sets.find((x) => x.path === own && names(x) === path) || sets.find((x) => names(x) === path) || null;
}
