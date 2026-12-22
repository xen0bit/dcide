/* The inspector: the selected node's fields, by kind - an ask node's
 * questions in the Ask tab's builder and what it reads, branches built
 * from conditions, a set node's variables, a sub-flow, an ending - or the
 * flow's own fields and its problems when no node is selected. */

import { app } from "../app.js";
import { button, field, fill, h, select } from "../dom.js";
import { Builder } from "../questions.js";
import { buildCond, defaultCond, matchTest, parseSetLines, setLines, testsFor } from "./conds.js";
import { condLabel, ports, refs, setTarget, takesBranches } from "./model.js";

const KIND_LABEL = { start: "Start", ask: "Ask", rule: "Rule", set: "Set", flow: "Sub-flow", end: "End" };
export const kindLabel = (k) => KIND_LABEL[k] || k;

const FLOW_GUIDE = `A flow asks questions in steps and branches on the answers. A run starts at Start and follows the wires: an Ask node asks the model about the inputs; its branches test the answers, the first that holds is taken, else "otherwise". A Rule branches on answers already given and variables, a Set changes variables, a Sub-flow runs another flow, and an End ends the run with an ending. Add nodes with the buttons above the graph, then drag from a node's dot to the node it goes to.`;

export class Inspector {
    constructor(view) {
        this.v = view;
        this.el = h("div.inspector");
    }

    get f() {
        return this.v.flow;
    }

    show(id) {
        this.id = id;
        const n = this.f?.nodes.find((x) => x.id === id);
        if (!this.f) return fill(this.el);
        if (!n) return this.flowPanel();
        const color = app.info.node.colors[n.kind];
        const idE = h("input.small", { type: "text", value: n.id, title: "the node's id: branches and conditions name it (Enter renames)" });
        const rename = async () => {
            const to = idE.value.trim();
            if (to === n.id) return;
            if (!(await this.v.renameNode(n.id, to))) idE.value = n.id;
        };
        idE.addEventListener("change", rename);
        const titleE = h("input", { type: "text", value: n.title || "", placeholder: "title", title: "a label for the graph; the model never sees it", oninput: () => {
            n.title = titleE.value || undefined;
            this.v.edited();
        } });
        this.issuesEl = h("div.issues");
        const head = h("div.nodehead",
            h("div.row.wrap", h("span.kindtag", { style: { background: color } }, kindLabel(n.kind)), idE, titleE,
                n.kind !== "start" ? button("Delete", () => this.v.removeNode(n.id), { class: "small", title: "remove this node and every wire to it (Delete)" }) : null),
            h("div.muted.small", app.info.node_kinds.find((k) => k.kind === n.kind)?.help || ""),
            this.issuesEl);
        const body = h("div.body");
        switch (n.kind) {
            case "start":
                body.append(h("p.muted", "Runs begin here. Connect its dot to the first node, usually an Ask."), this.targetRow(n, -1, "Next →"));
                break;
            case "ask":
                this.askBody(body, n);
                break;
            case "rule":
                body.append(h("p.muted", "Branches on answers already given, and on variables. The first branch whose conditions all hold is taken."));
                body.append(this.branches(n));
                break;
            case "set":
                body.append(this.setFields(n), this.targetRow(n, -1, "Next →"));
                break;
            case "flow":
                body.append(this.subflowFields(n), this.branches(n));
                break;
            case "end":
                body.append(this.endFields(n));
                break;
        }
        fill(this.el, head, body);
        this.showIssues();
    }

    /* showIssues lists the selected node's problems, from the last check. */
    showIssues() {
        if (!this.issuesEl) return;
        const list = (this.v.check?.issues || []).filter((i) => i.node === this.id);
        fill(this.issuesEl, list.map((i) => h(i.warning ? "div.warn" : "div.error", i.message)));
    }

    flowPanel() {
        this.issuesEl = null;
        const f = this.f;
        const name = h("input", { type: "text", value: f.name, oninput: () => {
            f.name = name.value.trim();
            this.v.edited();
            this.v.renderTitle();
        } });
        const summary = h("textarea", { rows: 3, value: f.summary || "", oninput: () => {
            f.summary = summary.value || undefined;
            this.v.edited();
        } });
        const steps = h("input.small", { type: "number", min: 0, value: f.max_steps ? String(f.max_steps) : "", placeholder: "100", title: "a run that takes more steps stops with an error, in case it loops", oninput: () => {
            f.max_steps = Number(steps.value) || undefined;
            this.v.edited();
        } });
        const issues = this.v.check?.issues || [];
        fill(
            this.el,
            h("h3", "The flow"),
            field("Name", name),
            field("What it is for", summary),
            field("Most steps", steps),
            h("h4", "Checks"),
            issues.length ? issues.map((i) => button(`${i.warning ? "" : "✗ "}${i.node ? `${i.node}: ` : ""}${i.message}`, () => i.node && this.v.select(i.node), { class: `issue ${i.warning ? "warn" : "error"}` })) : h("div.ok", "✓ The flow runs."),
            h("h4", "Sample inputs"),
            h("p.muted.small", `${(f.inputs || []).length} kept with the flow, to try it on.`),
            h("div.row", button("Use them", () => this.v.loadSampleInputs(), { disabled: !(f.inputs || []).length, title: "put the flow's sample inputs in the Inputs list" }), button("Keep the inputs", () => this.v.saveSampleInputs(), { title: "keep the Inputs list with the flow, as its samples" })),
            h("p.muted.small", FLOW_GUIDE),
        );
    }

    askBody(body, n) {
        const b = new Builder({ onchange: () => {
            if (b.problem() && b.mode === "json") return;
            const before = JSON.stringify(questionShape(n));
            n.questions = b.schema();
            this.v.edited();
            if (JSON.stringify(questionShape(n)) !== before) {
                clearTimeout(this.rebuildT);
                this.rebuildT = setTimeout(() => this.id === n.id && fill(branchBox, this.branches(n)), 300);
            }
        } });
        if (n.questions instanceof Map && n.questions.size) b.load(n.questions);
        const reads = h("input", { type: "text", value: (n.inputs || []).join(", "), placeholder: "every input", title: "the names of the inputs this node asks about, comma-separated (a file's name, item for the file of a run over each, or text); empty: every input. The model reads one text at a time, so a flow over two texts asks about each in its own node.", oninput: () => {
            const list = reads.value.split(",").map((s) => s.trim()).filter(Boolean);
            n.inputs = list.length ? list : undefined;
            this.v.edited();
        } });
        const branchBox = h("div", this.branches(n));
        body.append(b.el, field("Reads", reads), branchBox);
    }

    targetRow(n, port, text) {
        const pt = ports(n).find((p) => p.index === port);
        const others = this.f.nodes.filter((m) => m.id !== n.id && m.kind !== "start").map((m) => [m.id, `${m.id}${m.title ? ` (${m.title})` : ""}`]);
        const sel = select([["", "— nowhere —"], ...others], pt?.to || "", { onchange: () => {
            setTarget(n, port, sel.value);
            this.v.edited();
            this.v.draw();
        } });
        return h("div.row.target", h("span", text), sel);
    }

    /* branches edits a node's branches: conditions, each from a value and a
     * test, and where each branch goes; then where it goes otherwise. */
    branches(n) {
        if (!takesBranches(n.kind)) return h("div");
        const box = h("div.branches");
        const rs = refs(this.f, n).map((r) => (r.type === "ending" && !r.values.length ? { ...r, values: this.v.subflowEndings(r.ref === "ending" ? n : this.f.nodes.find((m) => `${m.id}.ending` === r.ref)) } : r));
        const again = () => {
            this.v.edited();
            this.v.draw();
            fill(box, this.branchesInner(n, rs, again));
        };
        fill(box, this.branchesInner(n, rs, again));
        return box;
    }

    branchesInner(n, rs, again) {
        const out = [h("h4", "Branches"), h("p.muted.small", "Tried in order: the first whose conditions all hold is taken.")];
        (n.branches || []).forEach((br, bi) => {
            const card = h("div.branch",
                h("div.row", h("strong", `${bi + 1}. when`), h("span.grow"),
                    button("↑", () => {
                        if (bi === 0) return;
                        [n.branches[bi - 1], n.branches[bi]] = [n.branches[bi], n.branches[bi - 1]];
                        again();
                    }, { class: "icon", title: "try this branch earlier" }),
                    button("↓", () => {
                        if (bi === n.branches.length - 1) return;
                        [n.branches[bi + 1], n.branches[bi]] = [n.branches[bi], n.branches[bi + 1]];
                        again();
                    }, { class: "icon", title: "try this branch later" }),
                    button("✕", () => {
                        n.branches.splice(bi, 1);
                        if (!n.branches.length) n.branches = undefined;
                        again();
                    }, { class: "icon", title: "remove this branch" })),
            );
            br.when.forEach((c, ci) => card.append(this.condRow(n, br, ci, rs, again)));
            card.append(
                h("div.row", button("+ and", () => {
                    br.when.push(defaultCond(rs[0]));
                    again();
                }, { class: "small", disabled: !rs.length })),
                this.targetRow(n, bi, "then go to →"),
            );
            out.push(card);
        });
        out.push(
            h("div.row", button("+ Branch", () => {
                n.branches = n.branches || [];
                n.branches.push({ when: [defaultCond(rs[0])], to: "" });
                again();
            }, { disabled: !rs.length, title: rs.length ? "a branch taken when its conditions all hold" : "this node has nothing to test yet: give it questions, or add ask or set nodes" })),
            this.targetRow(n, -1, n.branches?.length ? "Otherwise →" : "Next →"),
        );
        return out;
    }

    condRow(n, br, ci, rs, again) {
        const c = br.when[ci];
        const r = rs.find((x) => x.ref === c.ref);
        const refSel = select(rs.map((x) => [x.ref, x.label]), c.ref, { onchange: () => {
            br.when[ci] = defaultCond(rs.find((x) => x.ref === refSel.value));
            again();
        } });
        const rm = button("✕", () => {
            br.when.splice(ci, 1);
            if (!br.when.length) {
                n.branches.splice(n.branches.indexOf(br), 1);
                if (!n.branches.length) n.branches = undefined;
            }
            again();
        }, { class: "icon", title: "remove this condition" });
        if (!r) return h("div.row.cond", h("span.error", `${condLabel(c)} — not in this flow`), rm);
        const m = matchTest(c, r.type, r.values);
        if (!m) return h("div.row.cond", refSel, h("span.muted", condLabel(c).slice(c.ref.length + 1)), rm);
        const tests = testsFor(r.type);
        const t = tests[m.index];
        let valEl = null;
        const set = () => {
            const nc = buildCond(c.ref, r.type, Number(testSel.value), valEl ? valEl.value : "", r.values);
            if (!nc) return;
            br.when[ci] = nc;
            this.v.edited();
            this.v.draw();
        };
        const testSel = select(tests.map((x, i) => [String(i), x.label]), String(m.index), { onchange: () => {
            const nt = tests[Number(testSel.value)];
            let val = valEl ? valEl.value : "";
            if (nt.value === "pick" && r.values.length && !r.values.includes(val)) val = r.values[0];
            if (nt.value === "number" && !Number.isFinite(Number(val))) val = "0";
            br.when[ci] = buildCond(c.ref, r.type, Number(testSel.value), val, r.values) || buildCond(c.ref, r.type, Number(testSel.value), "0", r.values) || { ref: c.ref };
            again();
        } });
        if (t.value === "pick" && r.values.length) valEl = select(r.values, m.value, { onchange: set });
        else if (t.value) valEl = h("input.small", { type: "text", value: m.value, list: undefined, oninput: set });
        return h("div.row.cond", refSel, testSel, valEl, rm);
    }

    setFields(n) {
        const err = h("div.error");
        const ta = h("textarea.code", { rows: 5, value: setLines(n), oninput: () => {
            try {
                const { set, add } = parseSetLines(ta.value);
                n.set = set;
                n.add = add;
                err.textContent = "";
                this.v.edited();
            } catch (e) {
                err.textContent = e.message;
            }
        } });
        return h("div", h("p.muted.small", "One variable a line: name = value sets it (a number, true, false or text); name += 1 adds to it. Branches test variables as vars.name."), ta, err);
    }

    subflowFields(n) {
        const names = this.v.flowNames().filter((x) => x !== this.f.name);
        const sel = select([["", "— pick a flow —"], ...names.map((x) => [`${x}.flow.json`, x])], n.flow ? n.flow.split("/").pop() : "", { onchange: () => {
            n.flow = sel.value || undefined;
            this.v.edited();
            this.v.draw();
            this.show(n.id);
        } });
        if (n.flow && ![...sel.options].some((o) => o.value === n.flow.split("/").pop())) sel.append(h("option", { value: n.flow, selected: true }, `${n.flow} (not in this browser)`));
        return h("div", h("p.muted.small", "Runs another flow, from this browser's flows, on the same inputs; its ending (and variables) are this node's answers, for the branches below."), field("Runs", sel));
    }

    endFields(n) {
        const endings = this.f.nodes.filter((m) => m.kind === "end" && m.ending).map((m) => m.ending);
        const list = h("datalist#endings", [...new Set(endings)].map((e) => h("option", { value: e })));
        const e = h("input", { type: "text", value: n.ending || "", list: "endings", oninput: () => {
            n.ending = e.value.trim() || undefined;
            this.v.edited();
            this.v.draw();
        } });
        return h("div", h("p.muted.small", "Ends the run with this ending, such as approve or escalate. Several End nodes can share an ending; tests expect one."), field("Ending", e), list);
    }
}

function questionShape(n) {
    if (!(n.questions instanceof Map)) return [];
    return [...n.questions].map(([k, q]) => [k, q instanceof Map ? q.get("type") : "", q instanceof Map && q.get("criteria") instanceof Map ? [...q.get("criteria").keys()] : q instanceof Map ? q.get("criteria") : null]);
}
