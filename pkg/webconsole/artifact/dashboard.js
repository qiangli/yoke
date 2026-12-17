// One feed per page. On /sprint/ the full board already owns the stream.
(() => {
  const base = new URL(".", document.currentScript.src);
  const subscribers = new Set();
  let current, stream, generation = 0;
  const widgets = new Set(["work", "sessions", "quota", "resources", "steward", "ready"]);
  const url = path => new URL("api/sprint" + path, base);
  async function read(path) {
    const response = await fetch(url(path));
    if (!response.ok) throw new Error("Board unavailable");
    return response.json();
  }
  // The first 25 rows alone can hide a whole sprint or a quota account.
  async function expand(panel) {
    if (!widgets.has(panel.id) || panel.row_total <= (panel.rows || []).length) return panel;
    const rows = [...(panel.rows || [])];
    while (rows.length < panel.row_total) {
      const page = await read("/panel/" + panel.id + "?limit=2000&offset=" + rows.length);
      if (!page.rows?.length) break;
      rows.push(...page.rows);
    }
    return {...panel, rows};
  }
  async function publish(board) {
    const seq = ++generation;
    try {
      board ??= await read("");
      const panels = await Promise.all((board.panels || []).map(expand));
      if (seq !== generation) return;
      current = {...board, panels};
      subscribers.forEach(callback => callback(current));
    } catch {
      document.dispatchEvent(new Event("bashy-board-unavailable"));
    }
  }
  // The board and the local Steward window share one set of request cards.
  const style = document.createElement("style");
  style.textContent = `
    .bd-needs { border: 1px solid var(--primary); border-radius: .5rem; padding: .6rem .8rem; margin: .5rem 0 1rem; }
    .bd-needs[hidden] { display: none; }
    .bd-needs h2 { font-size: .9rem; margin: 0 0 .4rem; }
    .bd-need { border-top: 1px solid var(--border); padding: .45rem 0; }
    .bd-need:first-of-type { border-top: 0; }
    .bd-need .meta { color: var(--muted-foreground); font-size: .78rem; }
    .bd-need .acts { display: flex; flex-wrap: wrap; gap: .4rem; align-items: center; margin-top: .35rem; }
    .bd-need .rec { font-weight: 700; }
    .bd-need code { font-size: .78rem; }
    .bd-need .conversation-link svg { width: 1rem; height: 1rem; }
    bashy-trip .bd-need button, bashy-trip .bd-need input {
      padding: .4rem .6rem; border: 1px solid var(--border); border-radius: .45rem;
      color: var(--foreground); background: var(--card);
    }
    bashy-trip .bd-need button { cursor: pointer; }
    bashy-trip .bd-need .rec { border-color: var(--primary); color: var(--primary); }
  `;
  document.head.append(style);

  const el = (tag, cls, text) => {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined) n.textContent = text;
    return n;
  };

  // ---- formatting --------------------------------------------------------------

  function dur(secs) {
    if (!secs || secs < 0) return "";
    if (secs < 60) return secs + "s";
    if (secs < 3600) return Math.round(secs / 60) + "m";
    if (secs < 86400) return (secs / 3600).toFixed(1) + "h";
    return Math.round(secs / 86400) + "d";
  }

  // The Sprint and Meet apps share the launcher's <base href>, including when
  // the launcher itself is reached through an outpost proxy. Build links from
  // that base rather than spelling a root-relative /meet/ that would jump out of
  // the mounted app on a remote host.
  function meetHref(kind, ref) {
    const target = new URL(document.querySelector("#bd-page") ? "meet/" : "./", document.baseURI);
    target.searchParams.set(kind, ref);
    return target.href;
  }

  // THE GLYPH MUST AGREE WITH THE DESTINATION, and it did not.
  //
  // Two marks, and which one applies is a question about the DESTINATION, not
  // about the parameter name. A hash is the channel mark — this page already
  // uses it for "Everyone" in the composer's recipient menu — and a Meet room
  // IS a channel, so `room` keeps it. A speech bubble is the conversation mark.
  //
  // `chat` fell through to the hash because the branch tested only for `dm`. So
  // the one control that starts a CONVERSATION with an agent was drawn as a
  // broadcast marker: the icon said "everyone", the link meant "one agent".
  const CHANNEL_MARK = "M4 9h16M4 15h16M10 3 8 21M16 3l-2 18";
  const CONVERSATION_MARK = "M21 15a4 4 0 0 1-4 4H8l-5 3V7a4 4 0 0 1 4-4h10a4 4 0 0 1 4 4z";

  function conversationLink(kind, ref, label) {
    const a = el("a", "conversation-link");
    a.href = meetHref(kind, ref);
    a.title = label;
    a.setAttribute("aria-label", label);
    const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("viewBox", "0 0 24 24");
    svg.setAttribute("aria-hidden", "true");
    svg.setAttribute("fill", "none");
    svg.setAttribute("stroke", "currentColor");
    svg.setAttribute("stroke-width", "1.9");
    svg.setAttribute("stroke-linecap", "round");
    svg.setAttribute("stroke-linejoin", "round");
    const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
    path.setAttribute("d", kind === "room" ? CHANNEL_MARK : CONVERSATION_MARK);
    svg.append(path);
    a.append(svg);
    return a;
  }

  // needRowInUse says whether a person is typing in a row or has typed in it:
  // its reason box holds text, or it holds focus (typing has begun, the box may
  // still be empty). Such a row is never replaced by a refresh — replacing it
  // would clear the text, drop focus and caret, and rebuild its option buttons
  // — the same rule the filter bar and the open sprint cards already follow.
  function needRowInUse(row) {
    const input = row.querySelector("input[type=text]");
    if (!input) return false;
    return input.value !== "" || document.activeElement === input;
  }

  // renderNeeds is the "Needs you" alert: every request waiting on the human,
  // with its options (the recommendation marked). A signed-in owner answers with
  // the buttons; anyone else sees the shell line that answers it.
  //
  // It reconciles by request instead of rebuilding: a row in use (needRowInUse)
  // is kept exactly as it is across any number of updates, however its payload
  // changed, and a row is rebuilt only when it is not in use, or removed only
  // when its request is gone (answered elsewhere or expired).
  function renderNeeds(d, host = document.getElementById("bd-needs"), onAnswered) {
    const ns = d.needs_you || [];
    host.hidden = ns.length === 0;
    if (!ns.length) { host.replaceChildren(); return; }
    let head = host.querySelector(":scope > h2");
    if (!head) {
      head = el("h2");
      host.prepend(head);
    }
    head.textContent = "Needs you (" + ns.length + ")";
    const existing = [...host.querySelectorAll(":scope > .bd-need")];
    const matches = (row, n) => row.dataset.needId === n.id || row.dataset.need === n.short ||
      row.dataset.needId === (n.id || n.short) || row.dataset.need === (n.id || n.short);
    for (const row of existing) {
      if (!ns.some((n) => matches(row, n))) row.remove();
    }
    let ref = head;
    for (const n of ns) {
      let row = existing.find((r) => r.parentNode === host && matches(r, n));
      const inUse = d.can_answer && !!row && needRowInUse(row);
      if (!inUse) {
        const fresh = needEl(n, d.can_answer, onAnswered);
        if (row) row.replaceWith(fresh);
        row = fresh;
      }
      // Keep an in-use row where it is: moving it would drop focus and caret.
      if (!inUse && ref.nextElementSibling !== row) ref.after(row);
      if (row.parentNode === host) ref = row;
    }
  }

  function needEl(n, canAnswer, onAnswered) {
    const box = el("div", "bd-need");
    box.dataset.need = n.short;
    box.dataset.key = "need:" + (n.id || n.short);
    if (n.id) box.dataset.needId = n.id;
    const title = el("div", "t");
    title.append(el("strong", null, n.kind + ": "), document.createTextNode(n.title));
    box.append(title);
    const meta = el("div", "meta");
    const addBit = (text) => {
      if (meta.childNodes.length) meta.append(document.createTextNode(" · "));
      meta.append(document.createTextNode(text));
    };
    addBit(n.state);
    addBit(n.urgency);
    addBit("asked " + (dur(n.age_seconds) || "just now") + " ago");
    if (n.deadline) addBit("due " + new Date(n.deadline).toLocaleString());
    if (n.sprint) addBit("sprint " + n.sprint);
    if (n.from) {
      addBit("from " + n.from);
      // The same 1:1 chat link the sprint card puts beside its manager's name,
      // here beside the asker: 'from AGENT' is who to talk to about this request.
      // An unknown asker (no from) gets no link — there is nobody to address.
      meta.append(conversationLink("dm", n.from, "Chat 1:1 with " + n.from));
    }
    if (n.risk && n.risk.length) addBit("risk " + n.risk.join(", "));
    box.append(meta);
    if (n.refs && n.refs.length) box.append(el("div", "meta", "refs: " + n.refs.join(", ")));
    const acts = el("div", "acts");
    const opts = n.options || [];
    const optionLabel = o => (o.name || o.id) + (o.id === n.recommend ? " (recommended)" : "");
    if (canAnswer) {
      const reason = el("input");
      reason.type = "text";
      reason.placeholder = "reason (optional)";
      reason.setAttribute("aria-label", "Reason for " + n.title);
      const send = async (verdict, option, btn) => {
        btn.disabled = true;
        const r = await fetch(url("/needs/" + encodeURIComponent(n.id)), {
          method: "POST", headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ verdict, option, reason: reason.value }),
        }).catch((e) => ({ ok: false, json: async () => ({ error: String(e) }) }));
        if (!r.ok) {
          const body = await r.json().catch(() => ({}));
          const msg = el("span", "meta", "Not answered: " + (body.error || ("HTTP " + r.status)));
          msg.setAttribute("role", "alert");
          acts.append(msg);
          btn.disabled = false;
          return;
        }
        onAnswered?.(); // live feeds already deliver the change as a diff
      };
      for (const o of opts) {
        const b = el("button", "btn" + (o.id === n.recommend ? " rec" : ""), optionLabel(o));
        b.type = "button";
        b.addEventListener("click", () => send("allow", o.id, b));
        acts.append(b);
      }
      if (!opts.length) {
        const b = el("button", "btn rec", n.kind === "info" ? "Acknowledge" : "Allow");
        b.type = "button";
        b.addEventListener("click", () => send("allow", "", b));
        acts.append(b);
      }
      const no = el("button", "btn", opts.length ? "Decline all" : "Deny");
      no.type = "button";
      no.addEventListener("click", () => send("deny", "", no));
      acts.append(no, reason);
    } else {
      if (opts.length) acts.append(el("span", "meta", opts.map(optionLabel).join(" · ")));
      const login = el("a", null, "Sign in as the host owner");
      login.href = new URL("login", base);
      acts.append(login, document.createTextNode(" or run "), el("code", null, n.answer));
    }
    box.append(acts);
    return box;
  }

  window.bashyBoard = {
    el, dur, conversationLink, meetHref, renderNeeds,
    publish,
    rows(board, id) {
      const panel = board.panels?.find(p => p.id === id);
      return (panel?.rows || []).map(row => Object.fromEntries(
        panel.columns.map((name, i) => [name.toLowerCase(), row[i] ?? ""])));
    },
    subscribe(callback) {
      subscribers.add(callback);
      if (current) callback(current);
      if (!stream && !document.querySelector("#bd-page")) {
        stream = new EventSource(url("/stream"));
        stream.addEventListener("snapshot", e => publish(JSON.parse(e.data).board));
        stream.addEventListener("diff", () => publish());
        stream.onerror = () => publish();
      }
      return () => {
        subscribers.delete(callback);
        if (!subscribers.size) { stream?.close(); stream = null; }
      };
    }
  };
})();
