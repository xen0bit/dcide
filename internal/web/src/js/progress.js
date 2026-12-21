/* A progress bar for long work: what the server is doing, how far along it
 * is, for how long, and about how long is left, from the progress lines
 * the server streams ({"progress": snapshot}, see internal/progress). The
 * clock keeps going between lines. */

import { h } from "./dom.js";
import { progressText } from "./formats.js";

export class ProgressBar {
    constructor() {
        this.bar = h("progress", { max: 1 });
        this.text = h("span.progress-text");
        this.el = h("span.progressbar", { hidden: true }, this.bar, this.text);
        this.last = null;
        this.at = 0;
        this.timer = null;
    }

    /* start shows the bar, indeterminate, until the first line. */
    start(stage = "starting") {
        this.last = { stage, elapsed: 0, fraction: -1, eta: -1 };
        this.at = Date.now();
        this.el.hidden = false;
        this.draw();
        clearInterval(this.timer);
        this.timer = setInterval(() => this.draw(), 500);
    }

    /* show takes a snapshot from the server. */
    show(p) {
        if (!p) return;
        if (this.el.hidden) this.start();
        this.last = p;
        this.at = Date.now();
        this.draw();
        if (p.done) this.stop();
    }

    stop() {
        clearInterval(this.timer);
        this.timer = null;
        this.el.hidden = true;
        this.last = null;
    }

    draw() {
        const p = this.last;
        if (!p) return;
        const dt = p.done ? 0 : (Date.now() - this.at) / 1000;
        const now = { ...p, elapsed: (p.elapsed || 0) + dt, eta: p.eta >= 0 ? Math.max(p.eta - dt, 0) : -1 };
        if (p.fraction >= 0) this.bar.value = Math.min(p.fraction, 1);
        else this.bar.removeAttribute("value"); // indeterminate
        this.text.textContent = progressText(now);
        this.el.title = this.text.textContent;
    }
}
