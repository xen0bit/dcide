/* The page: tabs for Ask, Flows, Batch, Transcribe, Models, Settings and Agent,
 * as the window has them; a status line and a log under them; the server's
 * state polled. */

import { adoptKeyFromURL, call, onAuth, setKey } from "./api.js";
import { app, error, info, status } from "./app.js";
import { AgentView } from "./agent/view.js";
import { sentence, title } from "./agent/feed.js";
import { AskView } from "./ask.js";
import { BatchView } from "./batch.js";
import { button, fill, h, modal, select, tabs } from "./dom.js";
import { FlowsView } from "./flows/view.js";
import { ModelsView } from "./models.js";
import * as saved from "./saved.js";
import { SettingsView } from "./settings.js";
import { TranscribeView } from "./transcribe.js";

function applyTheme() {
    const t = app.prefs.theme;
    const dark = t === "dark" || (t === "system" && matchMedia("(prefers-color-scheme: dark)").matches);
    document.documentElement.dataset.theme = dark ? "dark" : "light";
}

async function askKey(again) {
    return modal("API key", (close) => {
        const input = h("input", { type: "password", autocomplete: "off" });
        return h("form", { onsubmit: (e) => {
            e.preventDefault();
            close(input.value.trim());
        } },
        h("p", again ? "That key was refused. Give a key this server takes (dcide serve --api-key-file)." : "This server wants an API key (dcide serve --api-key-file). The page keeps it for this tab only."),
        h("p.muted.small", "Or open the page as /ui/?key=KEY."),
        input,
        h("div.buttons", h("button.accent", { type: "submit" }, "Use it"), button("Cancel", () => close(null))));
    });
}

let refused = false;
onAuth(async () => {
    const k = await askKey(refused);
    refused = true;
    if (!k) return false;
    setKey(k);
    return true;
});

function helpText(name) {
    const help = app.info.help || {};
    const key = { Ask: "ask", Flows: "flows", Batch: "batch", Transcribe: "transcribe", Models: "models", Settings: "settings", Agent: "agent" }[name];
    return help[key] || "";
}

function showHelp(name) {
    return modal(`${name}: how it works`, () => [
        h("pre.help", helpText(name)),
        h("h3", "Words"),
        h("pre.help", app.info.help?.glossary || ""),
        h("h3", "Keys"),
        h("dl.kv", [
            ["Ctrl+Enter", "ask, run the flow, run the batch or transcribe"],
            ["Esc", "cancel what runs"],
            ["Ctrl+S", "keep the flow (Flows), or save the answer (Ask)"],
            ["Ctrl+O", "add files (Ask)"],
            ["Ctrl+Shift+C", "copy the dcide command that asks the same (Ask)"],
            ["Ctrl+Z / Ctrl+Y", "undo / redo (Flows)"],
            ["Delete", "remove the selected node (Flows)"],
            ["↑ / ↓, End", "select a call; follow the newest again (Agent)"],
            ["F1", "this help"],
        ].map(([k, v]) => [h("dt", k), h("dd", v)])),
    ], { wide: true });
}

async function main() {
    adoptKeyFromURL();
    applyTheme();
    matchMedia("(prefers-color-scheme: dark)").addEventListener("change", applyTheme);
    const root = document.getElementById("app");
    try {
        app.info = await call("info");
    } catch (e) {
        fill(root, h("div.fatal", h("h1", "dcide"), h("p", `The page cannot reach the server: ${e.message}`), button("Try again", () => location.reload())));
        return;
    }
    document.title = `dcide ${app.info.version || ""}`.trim();
    const ask = new AskView();
    const flows = new FlowsView();
    const batch = new BatchView();
    const transcribe = new TranscribeView();
    const models = new ModelsView();
    const settings = new SettingsView({ applyTheme });
    const agent = new AgentView();
    app.views = { ask, flows, batch, transcribe, models, settings, agent };

    const views = [
        { name: "Ask", content: ask.el, tip: "ask typed questions about text, pictures, video and sound" },
        { name: "Flows", content: flows.el, tip: "questions in steps, branching on the answers" },
        { name: "Batch", content: batch.el, tip: "the Ask tab's questions over many items" },
        { name: "Transcribe", content: transcribe.el, tip: "what sound and video say, written down" },
        { name: "Models", content: models.el, tip: "the model this server holds, and loading another" },
        { name: "Settings", content: settings.el, tip: "this page, the server's settings, and what this browser keeps" },
        { name: "Agent", content: agent.el, tip: "what AI agents do with dcide over MCP, as they do it" },
    ];
    const chip = h("span.chip.model", { title: "the model this server holds: Models for more" });
    const fileMenu = select([
        ["", "File ▾"],
        ["open", "Open a .dcide file…"],
        ["kept", "Open one kept in this browser…"],
        ["save-ask", "Save the ask as a file"],
        ["save-batch", "Save the batch as a file"],
        ["keep-ask", "Keep the ask in this browser…"],
        ["keep-batch", "Keep the batch in this browser…"],
    ], "", { class: "menu", onchange: (e) => {
        const v = e.target.value;
        e.target.value = "";
        ({ open: saved.openFiles, kept: saved.openKept, "save-ask": () => saved.saveFile("ask"), "save-batch": () => saved.saveFile("batch"), "keep-ask": () => saved.keep("ask"), "keep-batch": () => saved.keep("batch") })[v]?.();
    } });
    const wanted = location.hash.slice(1);
    const t = tabs(views, { onselect: (n) => {
        history.replaceState(null, "", `#${n.toLowerCase()}`);
        if (n === "Flows") flows.shown();
        if (n === "Models") models.refreshModels();
        if (n === "Settings") settings.refresh();
        if (n === "Agent") agent.shown();
    } });
    app.select = t.select;
    // An agent at work shows on its tab and in the status bar: the tab the
    // person is on stays theirs.
    const agentLine = button("", () => t.select("Agent"), { class: "small agentline", hidden: true, title: "show it in the Agent tab" });
    agent.onnews = (c, ended) => {
        t.tab("Agent").classList.toggle("news", !!c);
        agentLine.hidden = !c;
        if (c) agentLine.textContent = `${c.session.agent}: ${ended ? sentence(c) : title(c)}`;
    };
    const logToggle = button("Log", () => setLog(!app.prefs.logOpen), { class: "small", title: "what the page did, and what went wrong" });
    const logPane = h("div.logpane", h("div.row", h("strong", "Log"), h("span.grow"), button("Clear", () => {
        fill(app.logEl);
        app.warnings = 0;
        logToggle.textContent = "Log";
    }, { class: "small" })), app.logEl);
    const setLog = (on) => {
        app.prefs.logOpen = on;
        logPane.hidden = !on;
        logToggle.classList.toggle("on", on);
        if (on) {
            app.warnings = 0;
            logToggle.textContent = "Log";
        }
    };
    app.onWarn = () => {
        if (!app.prefs.logOpen) logToggle.textContent = `Log (${app.warnings})`;
    };
    const header = h("header.top", h("span.brand", "dcide"), t.el.querySelector(".tabstrip"), h("span.grow"), fileMenu, chip, button("?", () => showHelp(t.current()), { class: "icon", title: "how this tab works (F1)" }));
    const footer = h("footer.bottom", app.statusEl, h("span.grow"), agentLine, logToggle);
    fill(root, header, h("main", t.el.querySelector(".tabpanes")), logPane, footer);
    setLog(!!app.prefs.logOpen);
    const want = views.find((v) => v.name.toLowerCase() === wanted);
    if (want) t.select(want.name);

    let timer = null;
    let fast = false;
    const poll = async () => {
        clearTimeout(timer);
        try {
            const st = await call("status");
            app.lastStatus = st;
            const s = st.status;
            const model = s.info?.model || s.options?.model || app.info.model || "";
            chip.textContent = `${model} · ${s.state}`;
            chip.className = `chip model ${s.state}`;
            models.show(st);
            settings.showServer(st);
            fast = s.state === "loading";
        } catch (e) {
            chip.textContent = "server unreachable";
            chip.className = "chip model error";
        }
        timer = setTimeout(poll, fast ? 1000 : 5000);
    };
    app.refreshStatus = poll;
    app.pollFast = () => {
        fast = true;
        poll();
    };
    poll();

    document.addEventListener("keydown", (e) => {
        const mod = e.ctrlKey || e.metaKey;
        const cur = t.current();
        if (e.key === "F1") {
            e.preventDefault();
            showHelp(cur);
        } else if (mod && e.key === "Enter") {
            e.preventDefault();
            ({ Ask: () => ask.run(), Flows: () => flows.run(), Batch: () => batch.run(), Transcribe: () => transcribe.run() })[cur]?.();
        } else if (e.key === "Escape" && !document.querySelector("dialog[open]")) {
            ({ Ask: () => ask.cancel(), Flows: () => flows.cancel(), Batch: () => batch.cancel(), Transcribe: () => transcribe.cancel() })[cur]?.();
        } else if (mod && e.key.toLowerCase() === "s" && !e.shiftKey) {
            e.preventDefault();
            if (cur === "Flows") flows.save();
            else if (cur === "Ask") ask.saveResult();
        } else if (mod && e.key.toLowerCase() === "o" && cur === "Ask") {
            e.preventDefault();
            ask.inputs.pick();
        } else if (mod && e.shiftKey && e.key.toLowerCase() === "c" && cur === "Ask") {
            e.preventDefault();
            ask.copyCommand();
        }
    });
    window.addEventListener("beforeunload", (e) => {
        if (flows.dirty()) e.preventDefault();
    });
    await flows.init();
    info(`dcide ${app.info.version} · ${app.info.model}${app.info.speech ? " · speech" : ""}`);
    status("Ready");
}

main().catch((e) => {
    error(String(e?.stack || e));
    console.error(e);
});
