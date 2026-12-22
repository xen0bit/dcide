/* Aggregate results, in the panel beside the graph: a flow's runs over
 * each file, as a chart of how they ended and one of the answers to each
 * of its questions. Each has a bar a file, grouped by ending or answer. A
 * click on a bar shows its result. */

import { button, fill, h } from "../dom.js";
import { groupRuns } from "./each.js";
import { questionTypes } from "./model.js";

export class EachChart {
    constructor({ onpick, onclose }) {
        this.onpick = onpick;
        this.head = h("p.muted.small");
        this.charts = h("div.eachcharts");
        this.el = h("section.eachchart", { "aria-label": "Aggregate results" },
            h("div.row", this.head, h("span.grow"), button("×", onclose, { class: "icon", title: "Close the results (the runs stay in the history)" })),
            this.charts);
        this.clear();
    }

    clear() {
        clearTimeout(this.timer);
        this.timer = null;
        this.items = [];
        this.total = 0;
        this.sel = -1;
        this.shows = [];
        fill(this.charts);
    }

    /* start readies the charts for total runs of flow. */
    start(flow, endings, total) {
        this.clear();
        this.total = total;
        this.shows = [
            { title: "How they ended", order: endings || [], q: null },
            ...flow.nodes.filter((n) => n.kind === "ask").flatMap((n) => questionTypes(n).map((q) => ({ title: `${n.title || n.id}: ${q.name}`, order: q.values, q: { node: n.id, name: q.name } }))),
        ];
        this.draw();
    }

    /* add adds a finished run: {name, run, error}. Runs that finish close
     * together are drawn together. */
    add(item) {
        this.items.push(item);
        this.timer ??= setTimeout(() => this.draw(), 100);
    }

    addAll(items) {
        this.items = [...items];
        this.draw();
    }

    /* done says no more runs are coming, stopped or not. */
    done() {
        this.total = this.items.length;
        this.draw();
    }

    /* select marks file i's bar in every chart, and brings one into view
     * when none is. */
    select(i) {
        this.sel = i;
        const on = [];
        for (const b of this.charts.querySelectorAll("button.eachbar")) {
            const is = Number(b.dataset.index) === i;
            b.classList.toggle("on", is);
            b.setAttribute("aria-pressed", is ? "true" : "false");
            if (is) on.push(b);
        }
        const view = this.el.closest(".tabpane")?.getBoundingClientRect();
        const seen = (b) => {
            const r = b.getBoundingClientRect();
            return r.top >= view.top && r.bottom <= view.bottom;
        };
        if (view?.height && on.length && !on.some(seen)) on[0].scrollIntoView({ block: "nearest" });
    }

    draw() {
        clearTimeout(this.timer);
        this.timer = null;
        const n = this.items.length;
        this.head.textContent = `${n < this.total ? `${n} of ${this.total} files run` : `${n} files, each run on its own`}${n ? ". Click a bar for its result." : "…"}`;
        this.charts.className = `eachcharts ${this.total <= 12 ? "wide" : this.total <= 60 ? "" : "thin"}`;
        fill(this.charts, n ? this.shows.map((s) => h("div.eachshow", h("h4", s.title), h("div.eachgroups", groupRuns(this.items, s.order, s.q).map((g) => this.group(g))))) : null);
        this.select(this.sel);
    }

    group(g) {
        return h("div.eachgroup", { class: g.kind },
            h("div.eachname", { title: g.name }, h("span", g.name), " ", h("b", String(g.bars.length))),
            h("div.eachbars", g.bars.map((b) => {
                const f = h("span.eachfill", { class: b.strong ? "strong" : "" });
                f.style.height = `${Math.max(3, 100 * Math.max(0, Math.min(1, b.v)))}%`;
                return h("button.eachbar", { type: "button", title: b.title, "aria-label": b.title, dataset: { index: b.index }, onclick: () => this.onpick(b.index) }, f);
            })),
        );
    }
}
