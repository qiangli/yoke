// The standalone shell and the read-only-by-default Today viewer share
// the renderer. Only the shell starts a process or sends resize messages.
(function () {
"use strict";
const isDark = () => {
  const t = document.documentElement.getAttribute("data-theme");
  if (t) return t === "dark";
  return matchMedia("(prefers-color-scheme: dark)").matches;
};

function terminal(options) {
  return new Terminal({
    cursorBlink: true,
    fontFamily: 'ui-monospace, SFMono-Regular, Menlo, "Cascadia Mono", monospace',
    fontSize: 13,
    theme: isDark()
      ? { background: "#0b0b0d", foreground: "#fafafa", cursor: "#fafafa" }
      : { background: "#1b1b1f", foreground: "#f4f4f5", cursor: "#f4f4f5" },
    ...options,
  });
}

// The standalone terminal page.
// A full browser page, not a pane inside the launcher: the shell gets the whole
// viewport, browser history and zoom behave normally, and the tab can be kept
// open on its own.
//
// Its <base href> is the LAUNCHER's, so "term/ws" and "./" resolve correctly at
// / on loopback and under outpost's /matrix/h/<host>/app/<name>/ prefix alike.
const url = (p) => new URL(p, document.baseURI);
const statusEl = document.getElementById("status");

function start() {
  const host = document.getElementById("term");
  host.replaceChildren();
  statusEl.textContent = "";

  const term = terminal();
  const fit = new FitAddon.FitAddon();
  term.loadAddon(fit);
  term.open(host);
  fit.fit();

  const ws = url("term/ws");
  ws.protocol = ws.protocol === "https:" ? "wss:" : "ws:";
  ws.searchParams.set("cols", term.cols);
  ws.searchParams.set("rows", term.rows);

  const sock = new WebSocket(ws);
  sock.binaryType = "arraybuffer";
  const enc = new TextEncoder();

  sock.onopen = () => term.focus();
  // Binary frames both ways: raw PTY bytes, never re-encoded. Text frames are
  // reserved for control messages, which is why resize is JSON and input is not.
  sock.onmessage = (e) => {
    if (e.data instanceof ArrayBuffer) term.write(new Uint8Array(e.data));
    else term.write(e.data);
  };
  term.onData((d) => { if (sock.readyState === WebSocket.OPEN) sock.send(enc.encode(d)); });

  const sendSize = () => {
    if (sock.readyState !== WebSocket.OPEN) return;
    sock.send(JSON.stringify({ type: "size", cols: term.cols, rows: term.rows }));
  };
  const ro = new ResizeObserver(() => { try { fit.fit(); sendSize(); } catch (_) {} });
  ro.observe(host);

  const ended = (why) => {
    ro.disconnect();
    statusEl.replaceChildren();
    const msg = document.createElement("span");
    msg.textContent = why;
    const again = document.createElement("button");
    again.className = "btn";
    again.textContent = "New session";
    again.addEventListener("click", start);
    statusEl.append(msg, again);
  };
  // The server closes with a reason when it can (a shell that quit during its
  // own startup is the common one); 1006 means the connection simply dropped.
  sock.onclose = (e) => ended(e.reason || (e.code === 1006 ? "Connection lost." : "Session ended."));
  sock.onerror = () => ended("Connection failed.");
}

// A terminal is rarely wanted one at a time, and going back to the launcher to
// get a second one is a detour through a page that exists to be left. The +
// opens another in its own tab, which is what every app here does.
if (document.getElementById("term-page")) {
  document.getElementById("new-term").addEventListener("click", () => {
    window.open(url("term/"), "_blank", "noopener");
  });
  try {
    const cfg = JSON.parse(localStorage.getItem("bashy.apps.config") || "{}");
    if (cfg.theme && cfg.theme !== "system") document.documentElement.setAttribute("data-theme", cfg.theme);
  } catch (_) {}
  start();
  return;
}

// Output may ask xterm for arbitrary replies. Never send the general onData
// stream to a live session. Take translated keys from onKey, committed text
// from the input method, and mouse reports only in their originating event.
function userInput(term, host, send, explain, signal) {
  // The pane survives a switch back to chat. Dispose all event listeners
  // with the selected launch so an old screen or lease cannot linger.
  const capture = {capture: true, signal};
  const enc = new TextEncoder();
  let translated = false, composing = false;
  host.addEventListener("keydown", () => { translated = false; }, capture);
  term.onKey(({key, domEvent}) => {
    if (!domEvent.isTrusted || domEvent.isComposing || translated) return;
    // Some clients dispatch keypress even after a handled keydown.
    translated = true;
    send(enc.encode(key));
  });
  host.addEventListener("compositionstart", e => {
    composing = e.isTrusted && !term.options.disableStdin;
  }, capture);
  host.addEventListener("compositionend", e => {
    if (composing && e.data) send(enc.encode(e.data));
    composing = false;
  }, capture);
  host.addEventListener("paste", e => {
    e.preventDefault();
    e.stopPropagation();
    const text = e.clipboardData?.getData("text/plain")?.replace(/\r?\n/g, "\r");
    if (!text || term.options.disableStdin) return;
    const bracket = term.modes.bracketedPasteMode;
    const data = enc.encode(bracket ? "\x1b[200~" + text.replace(/[\x1b\u009b]/g, "") + "\x1b[201~" : text);
    if (data.length > 65536) return explain("Paste up to 64 KiB at a time.");
    if (!bracket && text.includes("\r") && !confirm("Paste multiple lines into this session?")) return;
    send(data);
  }, capture);

  let source;
  for (const type of ["input", "mousedown", "mouseup", "wheel"]) {
    host.addEventListener(type, e => { source = e; }, capture);
  }
  // eventPhase returns to NONE after dispatch. A later response, including
  // a response to a query split across multiple writes, cannot use this event.
  const fromUser = () => source?.isTrusted && source.eventPhase !== Event.NONE &&
    (!window.event || window.event === source);
  term.onData(text => {
    if (!fromUser()) return;
    if (source.type === "input" && (source.inputType !== "insertText" || source.isComposing)) return;
    send(enc.encode(text));
  });
  term.onBinary(text => {
    if (fromUser() && source.type !== "input") send(Uint8Array.from(text, ch => ch.charCodeAt(0)));
  });
}

// A phone shows its keyboard only for a visible field focused inside the tap,
// some phone keyboards send text in ways xterm reports outside the person's own
// event, and none has Esc or arrows. So a phone types into an ordinary line and
// presses the missing keys as buttons. Both send only what the person did.
function phoneKeys(term, send) {
  const enc = new TextEncoder();
  const field = Object.assign(document.createElement("input"), {
    type: "text", placeholder: "Type here", autocomplete: "off", spellcheck: false, enterKeyHint: "send",
  });
  field.setAttribute("aria-label", "Type into the terminal");
  field.setAttribute("autocapitalize", "off");
  field.setAttribute("autocorrect", "off");
  const row = document.createElement("form");
  row.className = "tc-type";
  const keys = document.createElement("div");
  const arrow = c => () => (term.modes.applicationCursorKeysMode ? "\x1bO" : "\x1b[") + c;
  for (const [label, name, value] of [
    ["Esc", "Escape", () => "\x1b"], ["Tab", "Tab", () => "\t"],
    ["↑", "Up", arrow("A")], ["↓", "Down", arrow("B")], ["←", "Left", arrow("D")], ["→", "Right", arrow("C")],
    ["⌫", "Delete", () => "\x7f"], ["Ctrl+C", "Control C", () => "\x03"], ["Enter", "Enter", () => "\r"],
  ]) {
    const key = document.createElement("button");
    key.type = "button";
    key.textContent = label;
    key.setAttribute("aria-label", name);
    // Keep the focus in the line, or the phone puts its keyboard away.
    key.addEventListener("pointerdown", e => e.preventDefault());
    key.addEventListener("mousedown", e => e.preventDefault());
    key.addEventListener("click", e => { if (e.isTrusted) send(enc.encode(value())); });
    keys.append(key);
  }
  row.append(field, keys);
  row.addEventListener("submit", e => {
    e.preventDefault();
    if (!e.isTrusted) return;
    const text = enc.encode(field.value);
    if (text.length > 65536 || !send(text.length ? text : enc.encode("\r"))) return;
    field.value = "";
    // A program reads a line and its Enter in one piece as a paste.
    if (text.length) setTimeout(() => send(enc.encode("\r")), 80);
  });
  return {row, field};
}

window.watchAgentTerminal = function (panel, key) {
  const host = panel.querySelector(".tc-screen");
  const action = panel.querySelector("button");
  const status = panel.querySelector("[role=status]");
  const partial = panel.querySelector(".tc-partial");
  const explain = text => { status.textContent = text; };
  let held = false, closed = false, control = false, reason = "";
  const term = terminal({
    disableStdin: true,
    logLevel: "off",
    linkHandler: {
      activate(event, uri) {
        let target;
        try { target = new URL(uri); } catch { return; }
        if (target.protocol !== "http:" && target.protocol !== "https:") return;
        if (confirm("Open this address?\n" + target.href)) window.open(target.href, "_blank", "noopener,noreferrer");
      }
    }
  });
  // Do not let screen output change the clipboard or the page title.
  for (const code of [0, 1, 2, 52]) term.parser.registerOscHandler(code, () => true);
  term.parser.registerCsiHandler({final:"J"}, params => {
    if (params[0] === 2) partial.hidden = true;
    return false;
  });
  host.replaceChildren();
  term.open(host);
  function fit() {
    if (!host.clientWidth) return;
    const size = Math.max(9, Math.min(16, Math.floor(Math.min(
      (host.clientWidth - 16) / (.62 * term.cols), host.clientHeight / (1.25 * term.rows)))));
    if (size !== term.options.fontSize) term.options.fontSize = size;
  }
  const observer = new ResizeObserver(fit);
  observer.observe(host);
  const url = new URL("/api/today/terminal", location.origin);
  url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
  url.searchParams.set("key", key);
  const socket = new WebSocket(url);
  socket.binaryType = "arraybuffer";
  function request(type) {
    if (socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify({type}));
  }
  function keyboard(owned, message) {
    held = owned;
    term.options.disableStdin = !held;
    action.textContent = held ? "Give it back" : "Take the keyboard";
    action.disabled = closed || !control;
    action.hidden = closed;
    if (phone) phone.row.hidden = !held;
    explain(message || (held ? "You hold the keyboard. Chat waits for an unfinished line." : reason || "Watching"));
  }
  const type = bytes => {
    if (!held || action.disabled || socket.readyState !== WebSocket.OPEN) return false;
    socket.send(bytes);
    return true;
  };
  const phone = matchMedia("(pointer: coarse)").matches ? phoneKeys(term, type) : null;
  if (phone) host.after(phone.row);
  keyboard(false, "Connecting…");
  partial.hidden = true;
  action.onclick = () => {
    if (closed || !control) return;
    action.disabled = true;
    request(held ? "release" : "take");
    if (phone && !held) {
      phone.row.hidden = false;
      phone.field.focus();
    }
  };
  const input = new AbortController();
  userInput(term, host, type, explain, input.signal);
  function visibility() { request(document.hidden ? "hidden" : "visible"); }
  document.addEventListener("visibilitychange", visibility);
  function end(message) {
    if (closed) return;
    closed = true;
    input.abort();
    action.onclick = null;
    partial.hidden = true;
    document.removeEventListener("visibilitychange", visibility);
    keyboard(false, message || "Session ended.");
    socket.close();
  }
  socket.onmessage = e => {
    if (closed) return;
    if (e.data instanceof ArrayBuffer) {
      term.write(new Uint8Array(e.data));
      return;
    }
    const m = JSON.parse(e.data);
    switch (m.type) {
      case "screen":
      case "geometry":
        // xterm parses writes asynchronously. Queue the width change
        // between the old and new frames so pending bytes cannot reflow
        // at the next width. A reset does not change keyboard ownership.
        term.write("", () => {
          term.reset();
          term.resize(m.cols, m.rows);
          partial.hidden = closed || !m.partial;
          fit();
        });
        if (m.type === "screen") {
          control = !!m.control;
          reason = m.reason;
          keyboard(held);
          if (document.hidden) visibility();
        }
        break;
      case "held":
        if (!panel.offsetWidth) {
          request("release");
          break;
        }
        keyboard(true);
        (phone ? phone.field : term).focus();
        break;
      case "watch":
      case "lost":
      case "refused":
        keyboard(false, m.message);
        break;
      case "ended":
        end(m.message);
        break;
    }
  };
  socket.onclose = e => end(e.code === 1000 ? "Session ended." : "Connection closed. Open Terminal again to watch.");
  return {
    hide() {
      if (held) {
        action.disabled = true;
        request("release");
      }
    },
    close() {
      end();
      observer.disconnect();
      term.dispose();
      host.replaceChildren();
      phone?.row.remove();
    }
  };
};
})();
