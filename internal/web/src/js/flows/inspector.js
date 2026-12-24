/* The inspector: the selected node's fields, by kind - an ask node's
 * questions in the Ask tab's builder and what it reads, branches built
 * from conditions, a set node's variables, a sub-flow, an ending - or the
 * flow's own fields and its problems when no node is selected. */

import { app } from "../app.js";
import { button, field, fill, h, select } from "../dom.js";
import { Builder } from "../questions.js";
import { buildCond, defaultCond, exprLines, matchTest, parseExprLines, parseSetLines, setLines, testsFor } from "./conds.js";
import { flowName } from "./family.js";
import { condLabel, ports, refs, runsFlow, setTarget, takesBranches } from "./model.js";

const KIND_LABEL = { start: "Start", ask: "Ask", rule: "Rule", set: "Set", flow: "Sub-flow", each: "Each", jq: "jq", end: "End" };
export const kindLabel = (k) => KIND_LABEL[k] || k;

const FLOW_GUIDE = `A flow asks questions in steps and branches on the answers. A run starts at Start and follows the wires: an Ask node asks the model about the inputs; its branches test the answers, the first that holds is taken, else "otherwise". A Rule branches on answers already given and variables, a Set changes variables, a Sub-flow runs another flow, an Each runs one over every file or finding, a jq reshapes what the run has, and an End ends the run with an ending. Add nodes with the buttons above the graph, then drag from a node's dot to the node it goes to.`;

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
                body.append(this.letField(n), this.branches(n));
                break;
            case "set":
                body.append(this.setFields(n), this.targetRow(n, -1, "Next →"));
                break;
            case "jq":
                body.append(this.jqFields(n), this.letField(n), this.targetRow(n, -1, "Next →"));
                break;
            case "flow":
                body.append(this.subflowFields(n), this.letField(n), this.branches(n));
                break;
            case "each":
                body.append(this.eachFields(n), this.letField(n), this.branches(n));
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
        const params = h("input", { type: "text", value: (f.params || []).join(", "), placeholder: "item", oninput: () => {
            const names = params.value.split(",").map((s) => s.trim()).filter(Boolean);
            f.params = names.length ? names : undefined;
            this.v.edited();
        } });
        const result = this.expr(f, "result", 'ending == "found" ? answers.look : nil');
        const files = h("input", { type: "text", value: (f.files || []).join(", "), placeholder: "every text file", spellcheck: false, oninput: () => {
            const ps = files.value.split(",").map((s) => s.trim()).filter(Boolean);
            f.files = ps.length ? ps : undefined;
            this.v.edited();
        } });
        const issues = this.v.check?.issues || [];
        fill(
            this.el,
            h("h3", "The flow"),
            field("Name", name),
            field("What it is for", summary),
            field("Most steps", steps),
            field("Params", params, "variables a run is given: what an Each or a Sub-flow of another flow passes this one, comma-separated"),
            field("Result", result, "an expression: what a run of this flow gives the Each that runs it"),
            field("Files", files, "of a folder the flow is run over, the files it reads: patterns such as *.c, src/**/*.py, and !test for those it does not, comma-separated"),
            this.outputs(),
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
        body.append(b.el, field("Reads", reads), this.letField(n), branchBox);
    }

    /* expr is a box for the expression o[key]. */
    expr(o, key, placeholder = "") {
        const e = h("input.code", { type: "text", value: o[key] || "", placeholder, spellcheck: false, oninput: () => {
            o[key] = e.value.trim() || undefined;
            this.v.edited();
        } });
        return e;
    }

    /* exprs is a box for the named expressions o[key], a line each. */
    exprs(o, key, placeholder) {
        const err = h("div.error");
        const ta = h("textarea.code", { rows: Math.max(2, Object.keys(o[key] || {}).length), value: exprLines(o[key]), placeholder, spellcheck: false, oninput: () => {
            try {
                o[key] = parseExprLines(ta.value);
                err.textContent = "";
                this.v.edited();
            } catch (e) {
                err.textContent = e.message;
            }
        } });
        return h("div", ta, err);
    }

    letField(n) {
        return field("Work out", this.exprs(n, "let", "severity = yes(answers.read.bad) ? \"high\" : \"low\""), "variables worked out from the answers so far, before the branches are tried: name = expression, one a line. dcide flow guide expressions says what one can be.");
    }

    /* outputs edits the files the flow makes as it ends. */
    outputs() {
        const box = h("div");
        const draw = () => {
            const outs = this.f.outputs || {};
            fill(box, h("h4", "Outputs"), h("p.muted.small", "Files a run makes as it ends, such as a report: text with {{expression}}, {{for x in list}} … {{end}} and {{if test}} … {{end}}; or an expression, written as JSON."),
                Object.keys(outs).sort().map((name) => {
                    const o = outs[name];
                    const nameE = h("input.grow", { type: "text", value: name, onchange: () => {
                        const to = nameE.value.trim();
                        if (!to || to === name || outs[to]) return void (nameE.value = name);
                        delete outs[name];
                        outs[to] = o;
                        this.v.edited();
                        draw();
                    } });
                    const isValue = o.value != null;
                    const text = Array.isArray(o.template) ? o.template.join("\n") : o.template || "";
                    const ta = h("textarea.code", { rows: isValue ? 1 : 6, value: isValue ? o.value : text, spellcheck: false, oninput: () => {
                        outs[name] = isValue ? { value: ta.value } : { template: ta.value.includes("\n") ? ta.value.split("\n") : ta.value };
                        this.v.edited();
                    } });
                    const kind = select([["template", "text"], ["value", "JSON of"]], isValue ? "value" : "template", { onchange: () => {
                        outs[name] = kind.value === "value" ? { value: "vars" } : { template: "" };
                        this.v.edited();
                        draw();
                    } });
                    return h("div.branch", h("div.row", nameE, kind, h("span.grow"), button("✕", () => {
                        delete outs[name];
                        if (!Object.keys(outs).length) this.f.outputs = undefined;
                        this.v.edited();
                        draw();
                    }, { class: "icon", title: "remove this output" })), ta);
                }),
                button("+ Output", () => {
                    this.f.outputs = this.f.outputs || {};
                    let name = "report.md";
                    for (let i = 2; this.f.outputs[name]; i++) name = `report-${i}.md`;
                    this.f.outputs[name] = { template: "# {{ending}}\n" };
                    this.v.edited();
                    draw();
                }, { class: "small" }));
        };
        draw();
        return box;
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
        const isExpr = c.expr != null;
        const refSel = select(rs.map((x) => [x.ref, x.label]), isExpr ? "" : c.ref, { onchange: () => {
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
        if (isExpr) {
            const e = h("input.code.grow", { type: "text", value: c.expr, spellcheck: false, title: "holds when this expression is true", oninput: () => {
                c.expr = e.value.trim() || "true";
                this.v.edited();
                this.v.draw();
            } });
            return h("div.row.cond", refSel, c.not ? h("span.muted", "not") : null, e, rm);
        }
        // What a sub-flow gives - its variables, its result - is not listed.
        const ofSub = runsFlow(n.kind) || this.f.nodes.some((m) => runsFlow(m.kind) && c.ref?.startsWith(`${m.id}.`));
        if (!r) return h("div.row.cond", ofSub ? h("span.muted", condLabel(c)) : h("span.error", `${condLabel(c)} — not in this flow`), rm);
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
                const { set, add, let: lets } = parseSetLines(ta.value);
                n.set = set;
                n.add = add;
                n.let = lets;
                err.textContent = "";
                this.v.edited();
            } catch (e) {
                err.textContent = e.message;
            }
        } });
        return h("div", h("p.muted.small", "One variable a line: name = value sets it (a number, true, false or text); name += 1 adds to it; name := expression works it out from the answers and variables so far. Branches test variables as vars.name."), ta, err);
    }

    /* jqFields edits a jq node: the program, and where its value goes. */
    jqFields(n) {
        const text = Array.isArray(n.jq) ? n.jq.join("\n") : n.jq || "";
        const ta = h("textarea.code", { rows: Math.max(6, text.split("\n").length), value: text, placeholder: ".vars.findings | group_by(.file)", spellcheck: false, oninput: () => {
            const lines = ta.value.split("\n");
            n.jq = !ta.value.trim() ? undefined : lines.length > 1 ? lines : ta.value;
            this.v.edited();
        } });
        const into = h("input", { type: "text", value: n.into || "", placeholder: "result", oninput: () => {
            n.into = into.value.trim() || undefined;
            this.v.edited();
            this.v.draw();
        } });
        return h("div", h("p.muted.small", "A jq program that reads the run: .vars, .answers.NODE.QUESTION, .inputs and .path. It gives one value (put several in [ ]), and reaches no file, network or environment."),
            field("Program", ta), field("Kept as", into, "the variable its value goes to: vars.NAME"));
    }

    subflowFields(n) {
        const held = this.v.heldNames();
        const names = this.v.flowNames().filter((x) => x !== this.v.whole().name).map((x) => `${x}.flow.json`).filter((x) => !held.includes(x));
        const sel = select([["", "— pick a flow —"], ...held.map((x) => [x, `${flowName(x)} (in this flow)`]), ...names.map((x) => [x, flowName(x)])], n.flow || "", { onchange: () => {
            n.flow = sel.value || undefined;
            this.v.edited();
            this.v.draw();
            this.show(n.id);
        } });
        if (n.flow && ![...sel.options].some((o) => o.value === n.flow)) {
            const kept = names.includes(n.flow.split("/").pop());
            sel.append(h("option", { value: n.flow, selected: true }, kept ? n.flow : `${n.flow} (not here)`));
            sel.value = n.flow;
        }
        const edit = button("Edit", () => this.v.openSub(n.flow), { disabled: !n.flow || (this.v.check?.missing || []).includes(n.flow), title: "open the flow it runs: one in this flow is edited in place" });
        const what = n.kind === "each" ? "Runs another flow, one in this flow or kept in this browser, once for each item of a list; each run reads the item's file alone, with any text." : "Runs another flow, one in this flow or kept in this browser, on the same inputs; its ending (and variables) are this node's answers, for the branches below.";
        return h("div", h("p.muted.small", what), field("Runs", h("div.row", sel, edit)), field("Gives it", this.exprs(n, "with", "strict = true"), "the flow's params: name = expression, one a line"));
    }

    eachFields(n) {
        const text = (key, placeholder) => {
            const e = h("input", { type: "text", value: n[key] || "", placeholder, oninput: () => {
                n[key] = e.value.trim() || undefined;
                this.v.edited();
                this.v.draw();
            } });
            return e;
        };
        const over = this.expr(n, "over", "inputs");
        over.addEventListener("input", () => this.v.draw());
        const onError = select([["", "stops the run"], ["skip", "is skipped"], ["collect", "is listed with its error"]], n.on_error === "fail" ? "" : n.on_error || "", { onchange: () => {
            n.on_error = onError.value || undefined;
            this.v.edited();
        } });
        return h("div", this.subflowFields(n),
            field("For each of", over, "a list: inputs is the run's files; windows(inputs) cuts long ones into pieces that fit the model; vars.findings is one made earlier"),
            field("Called", text("as", "item"), "the param the flow gets the item as: vars.item"),
            field("Collect in", text("collect", "results"), "the variable the runs' results are listed in"),
            field("One that fails", onError));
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
