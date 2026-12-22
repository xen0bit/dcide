/* The strip of bars under the graph: a flow's runs over each file, a bar a
 * file, grouped by how they ended or by a question's answer. A click on a
 * bar shows its file. */

import { button, fill, h, select } from "../dom.js";
import { groupRuns } from "./each.js";
import { questionTypes } from "./model.js";

export class EachChart {
    constructor({ onpick, onclose }) {
        this.onpick = onpick;
        this.head = h("span.muted.small");
        this.showWrap = h("label.inline.small");
        this.groups = h("div.eachgroups");
        this.el = h("section.eachchart", { hidden: true, "aria-label": "The runs over each file" },
            h("div.row", this.head, h("span.grow"), this.showWrap, button("×", onclose, { class: "icon", title: "Close the chart (the runs stay in the history)" })),
            this.groups);
        this.clear();
    }

    clear() {
        this.items = [];
        this.sel = -1;
        this.el.hidden = true;
    }

    /* start shows the chart for total runs of flow. */
    start(flow, endings, total) {
        this.items = [];
        this.total = total;
        this.sel = -1;
        this.endings = endings || [];
        this.questions = flow.nodes.filter((n) => n.kind === "ask").flatMap((n) => questionTypes(n).map((q) => ({ node: n.id, name: q.name, values: q.values })));
        this.show = select([["", "how they ended"], ...this.questions.map((q, i) => [String(i), `${q.node}: ${q.name}`])], "", {
            title: "What the bars show: each file's ending, by the probability behind the last branch taken; or its answer to a question",
            onchange: () => this.draw(),
        });
        fill(this.showWrap, "Show ", this.show);
        this.el.hidden = false;
        this.draw();
    }

    /* add adds a finished run: {name, run, error}. */
    add(item) {
        this.items.push(item);
        this.draw();
    }

    addAll(items) {
        this.items = [...items];
        this.draw();
    }

    /* done says no more runs are coming, stopped or not. */
    done() {
        this.total = this.items.length;
        if (!this.total) this.clear();
        else this.draw();
    }

    select(i) {
        this.sel = i;
        for (const b of this.groups.querySelectorAll("button.eachbar")) {
            const on = Number(b.dataset.index) === i;
            b.classList.toggle("on", on);
            b.setAttribute("aria-pressed", on ? "true" : "false");
            if (on) b.scrollIntoView({ block: "nearest", inline: "nearest" });
        }
    }

    draw() {
        const q = this.show.value === "" ? null : this.questions[Number(this.show.value)];
        const n = this.items.length;
        this.head.textContent = `${n < this.total ? `${n} of ${this.total} files run` : `${n} files, each run on its own`}${n ? ". Click a bar for its file." : "…"}`;
        fill(this.groups, groupRuns(this.items, q ? q.values : this.endings, q).map((g) =>
            h("div.eachgroup", { class: g.kind },
                h("div.eachname", { title: g.name }, h("span", g.name), " ", h("b", String(g.bars.length))),
                h("div.eachbars", g.bars.map((b) => {
                    const f = h("span.eachfill", { class: b.strong ? "strong" : "" });
                    f.style.height = `${Math.max(3, 100 * Math.max(0, Math.min(1, b.v)))}%`;
                    return h("button.eachbar", { type: "button", title: b.title, "aria-label": b.title, dataset: { index: b.index }, onclick: () => this.onpick(b.index) }, f, b.label ? h("span.eachlabel", b.label) : null);
                })),
            )));
        this.select(this.sel);
    }
}
