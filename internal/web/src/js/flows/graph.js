/* The flow drawn as the window draws it: a box a node, coloured by kind,
 * with its ways out listed on its right edge; an arrow from each to the
 * node it goes to. Drag a node to move it, drag from a way out's dot to a
 * node to wire it, drag the background to pan, and Ctrl+wheel (or the
 * buttons) to zoom. The path a run took lights up. */

import { h, s } from "../dom.js";
import { ports } from "./model.js";

let graphs = 0;

export class Graph {
    /* readonly graphs are looked at: nodes are selected, and nothing moves. */
    constructor({ geometry, onselect, onchange, onwire, onbegin, readonly = false }) {
        this.readonly = readonly;
        // Each graph its own arrowheads: those of one that is hidden do not draw.
        this.arrow = `arrow${++graphs}`;
        this.g = geometry; // {width, height, port_top, port_row, colors}
        this.onselect = onselect;
        this.onchange = onchange; // a node moved
        this.onwire = onwire; // (from, portIndex, to)
        this.onbegin = onbegin || (() => {}); // a change is about to be made
        this.svg = s("svg.graph", { tabindex: 0, class: readonly ? "readonly" : "" });
        this.layer = s("g");
        this.svg.append(
            s("defs", s("marker", { id: this.arrow, viewBox: "0 0 10 10", refX: 9, refY: 5, markerWidth: 10, markerHeight: 10, markerUnits: "userSpaceOnUse", orient: "auto-start-reverse" }, s("path", { d: "M0,0 L10,5 L0,10 z", class: "arrowhead" })),
                s("marker", { id: `${this.arrow}-lit`, viewBox: "0 0 10 10", refX: 9, refY: 5, markerWidth: 12, markerHeight: 12, markerUnits: "userSpaceOnUse", orient: "auto-start-reverse" }, s("path", { d: "M0,0 L10,5 L0,10 z", class: "arrowhead lit" }))),
            this.layer,
        );
        this.el = h("div.graphwrap", this.svg);
        this.zoom = 1;
        this.pan = { x: 40, y: 40 };
        this.selected = "";
        this.lit = []; // node ids, in order
        this.litProb = new Map();
        this.running = "";
        this.issues = new Map(); // node -> "error" | "warning"
        this.svg.addEventListener("pointerdown", (e) => this.down(e));
        this.svg.addEventListener("pointermove", (e) => this.move(e));
        this.svg.addEventListener("pointerup", (e) => this.up(e));
        this.svg.addEventListener("pointercancel", () => (this.drag = null));
        this.svg.addEventListener("wheel", (e) => {
            if (!e.ctrlKey && !e.metaKey) {
                this.pan.x -= e.deltaX;
                this.pan.y -= e.deltaY;
            } else {
                const p = this.point(e);
                this.zoomAt(this.zoom * (e.deltaY < 0 ? 1.1 : 1 / 1.1), p);
            }
            e.preventDefault();
            this.transform();
        }, { passive: false });
    }

    height(n) {
        return Math.max(this.g.height, this.g.port_top + ports(n).length * this.g.port_row + 4);
    }

    /* point is an event's position in the flow's coordinates. */
    point(e) {
        const r = this.svg.getBoundingClientRect();
        return { x: (e.clientX - r.left - this.pan.x) / this.zoom, y: (e.clientY - r.top - this.pan.y) / this.zoom };
    }

    zoomAt(z, p) {
        z = Math.max(0.25, Math.min(3, z));
        const sx = p.x * this.zoom + this.pan.x, sy = p.y * this.zoom + this.pan.y;
        this.zoom = z;
        this.pan.x = sx - p.x * z;
        this.pan.y = sy - p.y * z;
        this.transform();
    }

    zoomBy(f) {
        const r = this.svg.getBoundingClientRect();
        this.zoomAt(this.zoom * f, { x: (r.width / 2 - this.pan.x) / this.zoom, y: (r.height / 2 - this.pan.y) / this.zoom });
    }

    /* center is the middle of the view, in the flow's coordinates. */
    center() {
        const r = this.svg.getBoundingClientRect();
        return { x: (r.width / 2 - this.pan.x) / this.zoom, y: (r.height / 2 - this.pan.y) / this.zoom };
    }

    transform() {
        this.layer.setAttribute("transform", `translate(${this.pan.x} ${this.pan.y}) scale(${this.zoom})`);
    }

    fit() {
        const f = this.flow;
        if (!f || !f.nodes.length) return;
        const r = this.svg.getBoundingClientRect();
        if (!r.width || !r.height) return;
        let x1 = Infinity, y1 = Infinity, x2 = -Infinity, y2 = -Infinity;
        for (const n of f.nodes) {
            x1 = Math.min(x1, n.x);
            y1 = Math.min(y1, n.y);
            x2 = Math.max(x2, n.x + this.g.width + 120);
            y2 = Math.max(y2, n.y + this.height(n));
        }
        const pad = 30;
        this.zoom = Math.max(0.25, Math.min(1.5, Math.min((r.width - 2 * pad) / (x2 - x1), (r.height - 2 * pad) / (y2 - y1))));
        this.pan.x = pad - x1 * this.zoom;
        this.pan.y = pad - y1 * this.zoom;
        this.transform();
    }

    nodeAt(p) {
        const f = this.flow;
        for (let i = f.nodes.length - 1; i >= 0; i--) {
            const n = f.nodes[i];
            if (p.x >= n.x && p.x <= n.x + this.g.width && p.y >= n.y && p.y <= n.y + this.height(n)) return n;
        }
        return null;
    }

    down(e) {
        if (e.button !== 0 || !this.flow) return;
        this.svg.focus();
        const p = this.point(e);
        const port = e.target.closest?.("[data-port]");
        if (port && !this.readonly) {
            this.drag = { kind: "wire", from: port.dataset.node, index: Number(port.dataset.port), start: p, at: p };
        } else {
            const n = this.nodeAt(p);
            if (n && this.readonly) {
                this.onselect(n.id);
                return;
            }
            if (n) {
                this.drag = { kind: "node", node: n, dx: p.x - n.x, dy: p.y - n.y, moved: false };
                if (this.selected !== n.id) this.onselect(n.id);
            } else {
                this.drag = { kind: "pan", x: e.clientX - this.pan.x, y: e.clientY - this.pan.y, moved: false };
            }
        }
        this.svg.setPointerCapture(e.pointerId);
    }

    move(e) {
        const d = this.drag;
        if (!d) return;
        const p = this.point(e);
        if (d.kind === "node") {
            const x = Math.round((p.x - d.dx) / 10) * 10, y = Math.round((p.y - d.dy) / 10) * 10;
            if (x === d.node.x && y === d.node.y) return;
            if (!d.moved) this.onbegin();
            d.moved = true;
            d.node.x = x;
            d.node.y = y;
            this.draw();
        } else if (d.kind === "pan") {
            d.moved = true;
            this.pan.x = e.clientX - d.x;
            this.pan.y = e.clientY - d.y;
            this.transform();
        } else if (d.kind === "wire") {
            d.at = p;
            this.draw();
        }
    }

    up(e) {
        const d = this.drag;
        this.drag = null;
        if (!d) return;
        if (d.kind === "node" && d.moved) this.onchange();
        if (d.kind === "pan" && !d.moved) this.onselect("");
        if (d.kind === "wire") {
            const n = this.nodeAt(this.point(e));
            if (n && n.id !== d.from && n.kind !== "start") this.onwire(d.from, d.index, n.id);
            else if (!n && Math.hypot(d.at.x - d.start.x, d.at.y - d.start.y) > 20) this.onwire(d.from, d.index, "");
            this.draw();
        }
    }

    /* draw draws flow f. */
    draw(f = this.flow) {
        this.flow = f;
        const g = this.g;
        const layer = this.layer;
        layer.replaceChildren();
        if (!f) return;
        const byID = new Map(f.nodes.map((n) => [n.id, n]));
        const litEdges = new Set();
        for (let i = 0; i + 1 < this.lit.length; i++) litEdges.add(`${this.lit[i]}>${this.lit[i + 1]}`);
        const litNodes = new Set(this.lit);
        const edges = s("g.edges");
        const boxes = s("g.nodes");
        for (const n of f.nodes) {
            const hgt = this.height(n);
            const color = g.colors[n.kind] || "#888";
            const cls = ["node", n.kind];
            if (n.id === this.selected) cls.push("selected");
            if (litNodes.has(n.id)) cls.push("lit");
            if (n.id === this.running) cls.push("running");
            if (this.issues.get(n.id)) cls.push(this.issues.get(n.id));
            if (n.id === f.start) cls.push("start");
            const box = s("g", { class: cls.join(" "), transform: `translate(${n.x} ${n.y})` },
                s("rect", { width: g.width, height: hgt, rx: 6, class: "body" }),
                s("rect", { width: 6, height: hgt, rx: 3, fill: color, class: "stripe" }),
                s("text", { x: 14, y: 20, class: "title" }, clip(n.title || n.id, 20)),
                s("text", { x: 14, y: 36, class: "sub" }, clip(n.kind === "end" ? `ends ${n.ending || n.id}` : n.kind === "flow" ? `runs ${n.flow || "?"}` : n.kind === "each" ? `${n.flow || "?"} for each of ${n.over || "?"}` : n.kind === "jq" ? `jq ⇒ ${n.into || "?"}` : `${n.kind} · ${n.id}`, 26)),
            );
            if (this.issues.get(n.id)) box.append(s("text", { x: g.width - 8, y: 18, "text-anchor": "end", class: "issue" }, "!"));
            ports(n).forEach((pt, i) => {
                const py = g.port_top + i * g.port_row + g.port_row / 2 - 4;
                box.append(
                    s("text", { x: g.width - 14, y: py + 4, "text-anchor": "end", class: "port" }, clip(pt.label, 24)),
                    s("circle", { cx: g.width, cy: py, r: 6, class: pt.to ? "portdot wired" : "portdot", "data-node": n.id, "data-port": pt.index }, s("title", `${pt.label}: drag to the node it goes to`)),
                );
                const to = byID.get(pt.to);
                if (to) {
                    const x1 = n.x + g.width, y1 = n.y + py, x2 = to.x, y2 = to.y + Math.min(g.height, this.height(to)) / 2;
                    const lit = litEdges.has(`${n.id}>${to.id}`);
                    const bend = Math.max(40, Math.abs(x2 - x1) / 2);
                    const back = x2 < x1 + 20;
                    const d = back
                        ? `M${x1},${y1} C${x1 + 60},${y1} ${x2 - 60},${y2 - 80} ${x2},${y2}`
                        : `M${x1},${y1} C${x1 + bend},${y1} ${x2 - bend},${y2} ${x2},${y2}`;
                    edges.append(s("path", { d, class: lit ? "edge lit" : "edge", "marker-end": `url(#${this.arrow}${lit ? "-lit" : ""})` }));
                    const prob = this.litProb.get(`${n.id}>${to.id}`);
                    if (lit && prob != null) edges.append(s("text", { x: (x1 + x2) / 2, y: (y1 + y2) / 2 - 4, class: "prob", "text-anchor": "middle" }, `${Math.round(prob * 100)}%`));
                }
            });
            boxes.append(box);
        }
        layer.append(edges, boxes);
        const d = this.drag;
        if (d?.kind === "wire") {
            const n = byID.get(d.from);
            const i = ports(n).findIndex((p) => p.index === d.index);
            const y1 = n.y + g.port_top + i * g.port_row + g.port_row / 2 - 4;
            layer.append(s("line", { x1: n.x + g.width, y1, x2: d.at.x, y2: d.at.y, class: "edge wiring" }));
        }
        this.transform();
    }
}

function clip(t, n) {
    t = String(t);
    return [...t].length > n ? [...t].slice(0, n - 1).join("") + "…" : t;
}
