/* What the views share: the server's info, the preferences, the status
 * line and the log, and who answers (the model, or the person here). */

import { h } from "./dom.js";
import { prefs } from "./store.js";

export const app = {
    info: null,
    prefs: prefs(),
    human: false,
    views: {},
    statusEl: h("span.status"),
    logEl: h("ol.log"),
    warnings: 0,
    onHuman: new Set(),
    select: () => {},
};

globalThis.dcidePrefs = app.prefs;

export function status(text) {
    app.statusEl.textContent = text;
}

/* log adds a line to the log: level is "", "warn" or "error". */
export function log(level, text) {
    const li = h("li", { class: level }, h("time", new Date().toLocaleTimeString()), ` ${text}`);
    app.logEl.append(li);
    while (app.logEl.children.length > 500) app.logEl.firstChild.remove();
    li.scrollIntoView({ block: "nearest" });
    if (level === "error") status(text);
    if (level) {
        app.warnings++;
        app.onWarn?.();
    }
}

export const info = (t) => log("", t);
export const warn = (t) => log("warn", t);
export const error = (t) => log("error", t);

export function setHuman(on) {
    app.human = on;
    for (const f of app.onHuman) f(on);
    status(on ? "You answer the questions now, in a dialog, instead of the model" : "The model answers the questions again");
}

export function savePrefs(p) {
    Object.assign(app.prefs, p);
    globalThis.dcidePrefs = app.prefs;
}
