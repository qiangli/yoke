// One feed per page. On /sprint/ the full board already owns the stream.
(() => {
  const base = new URL(".", document.currentScript.src || document.baseURI);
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
    const rows = [...(panel.rows || [])], badges = [...(panel.badges || [])];
    while (rows.length < panel.row_total) {
      const page = await read("/panel/" + panel.id + "?limit=2000&offset=" + rows.length);
      if (!page.rows?.length) break;
      rows.push(...page.rows);
      badges.push(...(page.badges || []));
    }
    return {...panel, rows, badges};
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
    :root { --ab-assistant:#7c3aed; --ab-steward:#0f766e; --ab-manager:#1d4ed8; --ab-worker:#57534e; }
    @media (prefers-color-scheme:dark) { :root:not([data-theme=light],.light) { --ab-assistant:#c4b5fd; --ab-steward:#5eead4; --ab-manager:#93c5fd; --ab-worker:#d6d3d1; } }
    :root:is([data-theme=dark],.dark) { --ab-assistant:#c4b5fd; --ab-steward:#5eead4; --ab-manager:#93c5fd; --ab-worker:#d6d3d1; }
    .agent-badge { all:unset; box-sizing:border-box; display:inline-flex; flex-wrap:wrap; align-items:center; gap:.15rem .55rem; width:fit-content; max-width:100%; font:600 .8rem/1.3 inherit; font-size:.8rem; font-weight:600; line-height:1.3; color:var(--foreground); }
    button.agent-badge { cursor:pointer; min-height:28px; padding:.1rem .5rem; border:1px solid var(--border); border-radius:.6rem; }
    button.agent-badge:hover, button.agent-badge[aria-expanded=true] { border-color:var(--primary); }
    button.agent-badge:focus-visible { outline:2px solid var(--primary); outline-offset:2px; }
    .agent-badge > span { display:inline-flex; align-items:center; gap:.3rem; }
    .agent-badge svg { flex:none; width:1.15rem; height:1.15rem; }
    .agent-badge .ab-role { color:var(--ab); }
    .agent-badge .ab-level svg { height:1.2em; } .agent-badge .ab-level path { fill:currentColor; fill-rule:evenodd; }
    .agent-badge .ab-how { font-size:.72rem; font-weight:400; color:var(--muted-foreground); }
    .ab-legend { display:flex; flex-wrap:wrap; gap:.35rem 1.6rem; margin:0 0 1rem; font-size:.82rem; color:var(--foreground); }
    .ab-legend > span { display:inline-flex; flex-wrap:wrap; align-items:center; gap:.3rem .8rem; }
    .ab-legend > span > span { display:inline-flex; align-items:center; gap:.3rem; white-space:nowrap; }
    .ab-legend svg { flex:none; width:1.2em; height:1.2em; }
    .ab-legend > span + span path { fill:currentColor; fill-rule:evenodd; }
    #agent-card { position:fixed; inset:auto; z-index:50; box-sizing:border-box; margin:0; width:min(22rem,calc(100vw - 16px)); padding:.8rem .9rem; border:1px solid var(--border); border-radius:.8rem; color:var(--foreground); background:var(--card); box-shadow:0 8px 30px #0003; font-size:.88rem; line-height:1.45; overflow-wrap:anywhere; }
    #agent-card dl { display:grid; grid-template-columns:auto 1fr; gap:.25rem .8rem; margin:.5rem 0 0; }
    #agent-card dt { color:var(--muted-foreground); }
    #agent-card dd { margin:0; }
    #agent-card p { margin:.5rem 0 0; }
    .bd-needs { border: 1px solid var(--primary); border-radius: .5rem; padding: .6rem .8rem; margin: .5rem 0 1rem; }
    .bd-needs[hidden] { display: none; }
    .bd-needs h2 { font-size: .9rem; margin: 0 0 .4rem; }
    .bd-needs h2 .sev { color: #dc2626; text-transform: uppercase; font-size: .72rem; letter-spacing: .05em; }
    .bd-needs:has(> h2 .sev) { border-left: .35rem solid #dc2626; }
    .need-host, .bd-need .command { display:flex; align-items:center; flex-wrap:wrap; gap:.6rem; margin:.6rem 0; }
    .bd-need { overflow-wrap:anywhere; border-top: 1px solid var(--border); padding: .45rem 0; }
    .bd-need:first-of-type { border-top: 0; }
    .bd-need .meta { color: var(--muted-foreground); font-size: .78rem; }
    .bd-need .acts { display: flex; flex-wrap: wrap; gap: .4rem; align-items: center; margin-top: .35rem; }
    .bd-need .rec { font-weight: 700; }
    .bd-need .acts .opt { flex: 1 1 16rem; text-align: left; overflow-wrap: anywhere; }
    .bd-need .opt .name { display: block; font-weight: 400; }
    .bd-need .plain, .bd-need .decline, .bd-need .reason { flex: 1 1 100%; display: flex; flex-wrap: wrap; align-items: center; gap: .4rem; }
    .bd-need .decline { margin-top: .3rem; padding-top: .35rem; border-top: 1px dashed var(--border); }
    .bd-need .reason textarea { flex:1 1 100%; box-sizing:border-box; width:100%; resize:vertical; font:inherit; font-size:16px; line-height:1.4; padding:.4rem .6rem; border:1px solid var(--border); border-radius:.45rem; color:var(--foreground); background:var(--card); }
    .bd-need .talk { margin-top:.35rem; }
    .bd-need .conversation-link.discuss { display:inline-flex; align-items:center; gap:.4rem; box-sizing:border-box; width:auto; height:auto; min-width:44px; min-height:44px; max-width:100%; flex:none; margin:0; padding:.4rem .8rem; color:var(--foreground); }
    .bd-need .what { margin-top: .15rem; }
    .bd-need .opt .note { display: block; font-weight: 400; font-size: .78rem; color: var(--muted-foreground); }
    .bd-need code { font-size: .78rem; }
    .bd-need .conversation-link svg { width: 1rem; height: 1rem; }
    .bd-needs .bd-reports { margin-top: .5rem; border-top: 1px solid var(--border); padding-top: .45rem; }
    .bd-reports summary { cursor: pointer; }
    .bd-reports summary .meta { margin-left: .4rem; }
    .bd-reports .bd-need { border-top: 0; padding: .35rem 0; }
    bashy-trip .bd-need button {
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

  // ---- who is this agent: its role and level --------------------------------------
  // The one part every page draws. All words come from the record
  // (pkg/team/badge.go); here are only the marks.
  const ROLE_MARKS = {
    // The two short strokes render as dots with round line caps.
    assistant: "M3 5h18v14H3zM9 12h.01M15 12h.01",
    steward: "M3 11 12 4l9 7M6 10v10h12V10M12 13v3",
    manager: "M6 21V4M6 5h12l-3 4 3 4H6",
    worker: "M15.500 4a5 5 0 0 0-5.100 6.900L4 17.300V20h2.700l6.400-6.400A5 5 0 0 0 20 8.500l-3 2.500-4-4z",
  };
  function drawing(path, box, width) {
    const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("viewBox", box);
    svg.setAttribute("aria-hidden", "true");
    const line = document.createElementNS(svg.namespaceURI, "path");
    for (const [k, v] of Object.entries({d: path, fill: "none", stroke: "currentColor", "stroke-width": width, "stroke-linejoin": "round", "stroke-linecap": "round"})) line.setAttribute(k, v);
    svg.append(line);
    return svg;
  }
  function levelMark(n) {
    // One to three bars, then stars cut out of a plate, like a shoulder board:
    // nobody counts past three, and no loose star looks like a favourite.
    const stars = n > 3, count = stars ? n - 3 : n, step = stars ? 18 : 9;
    const wide = count * step + (stars ? 6 : 0);
    let path = stars ? "M3 0h" + (wide - 6) + "a3 3 0 0 1 3 3v18a3 3 0 0 1-3 3h-" + (wide - 6) + "a3 3 0 0 1-3-3v-18a3 3 0 0 1 3-3z" : "";
    for (let i = 0; i < count; i++) path += stars ? "M" + (12 + i * step) + " 4l2.3 5.3 5.7.5-4.3 3.9 1.3 5.6-5-3-5 3 1.3-5.6-4.3-3.9 5.7-.5z" : "M" + (2 + i * step) + " 3h5v18h-5z";
    const mark = drawing(path, "0 0 " + wide + " 24", 0);
    mark.style.width = wide / 24 * 1.2 + "em";
    return mark;
  }
  // The words for the short marks, once at the top of a page.
  function badgeLegend() {
    const n = el("p", "ab-legend");
    const part = (mark, word) => { const e = el("span"); e.append(mark, word); return e; };
    const roles = el("span"), levels = el("span");
    for (const [role, word] of [["assistant", "Assistant"], ["steward", "Steward"], ["manager", "Manager"], ["worker", "Worker"]]) {
      const e = part(drawing(ROLE_MARKS[role], "0 0 24 24", 2), word);
      e.style.color = "var(--ab-" + role + ")";
      roles.append(e);
    }
    levels.append("Level:");
    for (let i = 5; i; i--) levels.append(part(levelMark(i), "L" + i));
    levels.append(part(el("span", "", "–"), "not known"));
    n.append(roles, levels);
    return n;
  }
  const cardLines = b => [["Roles", b.roles?.join(", ")], ["Expect", b.expect], ["Take care", b.care],
    ["Runs on", b.about || "Not known"], ["Our record", b.record]].filter(([, text]) => text);

  // still: inside another button, where a second control is not allowed. Its
  // card is the tooltip then. word: false where the text beside it says the role.
  // short: marks only, on a page that shows the legend.
  function agentBadge(b, {still = false, word = true, short = false} = {}) {
    const n = el(still ? "span" : "button", "agent-badge");
    n.agent = b;
    n.dataset.level = b.level;
    n.dataset.how = b.how || "unknown";
    if (Object.hasOwn(ROLE_MARKS, b.role)) {
      n.dataset.role = b.role;
      const role = el("span", "ab-role");
      role.style.setProperty("--ab", "var(--ab-" + b.role + ")");
      role.append(drawing(ROLE_MARKS[b.role], "0 0 24 24", 2));
      if (word && !short) role.append(el("span", "ab-word", b.role_word));
      n.append(role);
    }
    const level = el("span", "ab-level");
    if (b.level) {
      level.append(levelMark(b.level));
      if (!short) level.append(el("span", "", b.level_text), el("span", "ab-how", b.how));
      else if (b.how === "with help") level.append(el("span", "", "X"));
    } else {
      level.append(el("span", "", "–"));
      if (!short) level.append(el("span", "ab-how", b.level_word));
    }
    n.append(level);
    if (still) {
      n.title = [b.level_word, ...cardLines(b).map(line => line.join(": ")), b.note].filter(Boolean).join("\n");
      return n;
    }
    n.type = "button";
    n.setAttribute("aria-label", [b.role_word, b.level ? "level " + b.level_text + " " + b.how : b.level_word].filter(Boolean).join(", ") + ". About " + (b.name || "this agent"));
    n.setAttribute("aria-expanded", "false");
    // Not on pointerenter: that also comes when the page shifts under a resting
    // pointer, and the card would cover what the person is about to click.
    n.onpointermove = e => { if (e.pointerType === "mouse" && !cardPinned && cardOwner !== n) openCard(n, b); };
    n.onpointerleave = e => { if (e.pointerType === "mouse" && !cardPinned) closeCard(); };
    n.onfocus = () => { if (n.matches(":focus-visible") && cardOwner !== n) openCard(n, b); };
    n.onblur = () => setTimeout(() => { if (cardOwner === n && n.isConnected) closeCard(); });
    n.onclick = e => {
      e.stopPropagation();
      if (cardPinned && cardOwner === n) return closeCard();
      openCard(n, b);
      cardPinned = true;
    };
    return n;
  }

  let agentCard, cardOwner, cardRow, cardPinned = false;
  // The row a badge stands in, by the key its page gave it; else the agent.
  const rowOf = n => n.closest("[data-key]")?.dataset.key || n.agent.name;
  function closeCard() {
    cardOwner?.setAttribute("aria-expanded", "false");
    cardOwner?.removeAttribute("aria-describedby");
    cardOwner = null;
    cardPinned = false;
    if (agentCard) agentCard.hidden = true;
  }
  function openCard(owner, b) {
    closeCard();
    if (!agentCard) {
      agentCard = el("div");
      agentCard.id = "agent-card";
      agentCard.setAttribute("role", "tooltip");
      document.body.append(agentCard);
      addEventListener("keydown", e => { if (e.key === "Escape") closeCard(); });
      addEventListener("pointerdown", e => { if (cardOwner && !agentCard.contains(e.target) && !cardOwner.contains(e.target)) closeCard(); });
      addEventListener("scroll", placeCard, true);
      addEventListener("resize", placeCard);
    }
    agentCard.hidden = false;
    fillCard(owner, b);
  }
  function fillCard(owner, b) {
    const lines = el("dl");
    for (const [name, text] of cardLines(b)) lines.append(el("dt", "", name), el("dd", "", text));
    agentCard.replaceChildren(el("strong", "", [b.name, b.role_word, b.level_word].filter(Boolean).join(" · ")), lines);
    if (b.note) agentCard.append(el("p", "ab-note", b.note));
    cardOwner = owner;
    cardRow = rowOf(owner);
    owner.setAttribute("aria-expanded", "true");
    owner.setAttribute("aria-describedby", agentCard.id);
    placeCard();
  }
  // Under the badge, or above it where the window ends, never cut off. It
  // follows the badge when the page scrolls and closes when the badge is gone.
  function placeCard() {
    if (!cardOwner?.isConnected) return;
    const at = cardOwner.getBoundingClientRect(), size = agentCard.getBoundingClientRect();
    if (!at.width || at.bottom < 0 || at.top > innerHeight) return closeCard();
    const below = at.bottom + 6 + size.height <= innerHeight;
    agentCard.style.left = Math.max(8, Math.min(at.left, innerWidth - size.width - 8)) + "px";
    agentCard.style.top = Math.max(8, below ? at.bottom + 6 : at.top - 6 - size.height) + "px";
  }
  // A page that draws its list again replaces the badge under an open card. The
  // card goes on with the new one and what that says now, and closes when there
  // is none.
  new MutationObserver(() => {
    if (!cardOwner || cardOwner.isConnected) return;
    const next = [...document.querySelectorAll("button.agent-badge")].find(n => n.offsetWidth && rowOf(n) === cardRow);
    if (!next) return closeCard();
    fillCard(next, next.agent);
  }).observe(document.documentElement, {childList: true, subtree: true});

  // The name beside a badge. The badge says the level, so the name does not.
  const agentName = (b, otherwise) => b ? [b.name, b.about].filter(Boolean).join(" · ") : otherwise;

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

  function copyButton(command, cls = "btn copy") {
    const button = el("button", cls, "Copy");
    button.type = "button";
    button.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(command);
        button.textContent = "Copied!";
      } catch {
        button.textContent = "Select the command to copy";
      }
      setTimeout(() => { button.textContent = "Copy"; }, 1500);
    });
    return button;
  }

  // A value this tab keeps from page to page. No value clears it.
  const keep = (key, value) => {
    try {
      if (value === undefined) return sessionStorage.getItem(key);
      if (value) sessionStorage.setItem(key, value); else sessionStorage.removeItem(key);
    } catch {}
    return null;
  };

  // talkTo makes a link open the 1:1 chat with the asker, with a reference to
  // the request ready in the message field. The chat only holds it: nothing is
  // sent, and nothing written there answers the request. Today's chat finds the
  // session that runs now; where it cannot be opened, Meet takes the words.
  function talkTo(a, n, mount) {
    const draft = 'About your request "' + String(n.title || n.description || "").replace(/\s+/g, " ").trim() + '" (#' + n.short + "): ";
    const today = new URL("today/", mount);
    const held = mount.pathname === base.pathname && (!!document.getElementById("today-chat-card") ||
      today.pathname === "/today/" && !!document.querySelector('.page-links a[href="today/"]'));
    if (!held) {
      const meet = new URL("meet/", mount);
      meet.searchParams.set("dm", n.from);
      meet.searchParams.set("prefill", draft);
      if (n.sprint) meet.searchParams.set("sprint", n.sprint);
      a.href = meet.href;
    } else a.href = today.href;
    a.addEventListener("click", (e) => {
      keep("needs.back", JSON.stringify({ id: n.id || n.short, page: location.pathname, at: Date.now() }));
      if (!held) return;
      keep("today.discuss", JSON.stringify({ from: n.from, label: n.from_label || n.from, draft }));
      // The chat is on this page, or around it: open it here.
      const chat = document.getElementById("today-chat-card") ? window :
        window.parent !== window && window.parent.document.getElementById("today-chat-card") ? window.parent : null;
      if (chat) {
        e.preventDefault();
        chat.document.dispatchEvent(new chat.Event("today-discuss"));
        return;
      }
      const here = document.querySelector(".page-links a[aria-current][data-beside]");
      keep("today.chat", "open");
      keep("today.beside", here?.pathname || "");
    });
  }

  // Back from the chat, the person is shown the card they left. The page held
  // beside the chat shows it too, and leaves the mark for the way back.
  let leftCardShown = false;
  function showLeftCard(host) {
    let back;
    try { back = JSON.parse(keep("needs.back")); } catch {}
    if (leftCardShown || !back || back.page !== location.pathname || back.at >= performance.timeOrigin ||
      Date.now() - back.at > 3600000) return;
    const row = host.querySelector('.bd-need[data-need-id="' + CSS.escape(back.id) + '"]');
    if (!row) return;
    // On the board the list stands in a panel, closed on a new visit.
    if (!row.offsetParent && host.id === "bd-needs") document.dispatchEvent(new CustomEvent("bashy-plan", { detail: { still: true } }));
    if (!row.offsetParent) return;
    leftCardShown = true;
    if (window.top === window) keep("needs.back", "");
    // After the browser has put back its own scroll position. Only this
    // window moves: a held page must not move the one around it.
    setTimeout(() => {
      const r = row.getBoundingClientRect();
      window.scrollTo(0, scrollY + r.top - Math.max(0, innerHeight - r.height) / 2);
    }, 100);
  }

  // The reason box grows with its words up to half the screen. It never
  // shrinks one the person dragged larger.
  function grow(box) {
    if (!box.clientHeight) return;
    const height = Math.min(box.scrollHeight + box.offsetHeight - box.clientHeight, innerHeight / 2);
    if (height > box.offsetHeight) box.style.height = height + "px";
  }

  // askBack offers to ask the requester what happens: the same 1:1 chat the
  // card links to beside the asker's name, as a control with words on it.
  function askBack(n, mount) {
    const a = el("a", "btn ask-back", "Ask " + (n.from_label || n.from) + " for details");
    talkTo(a, n, mount);
    return a;
  }

  // needRowInUse says whether a row is under the reader: the person is typing
  // in it or has typed in it (its reason box holds text, or the keyboard is in
  // it), or the pointer rests on it. Such a row is never replaced by a refresh
  // — replacing it would clear the text, drop focus and caret, and rebuild its
  // option buttons under the reader's eyes — the same rule the filter bar and
  // the open sprint cards already follow.
  function needRowInUse(row) {
    if (row.contains(document.activeElement) || row.matches(":hover")) return true;
    const input = row.querySelector("textarea");
    return !!input && input.value !== "";
  }

  // renderNeeds is the "Needs you" alert: every request waiting on the human,
  // with its options (the recommendation marked), and, apart from them and
  // folded, the reports that need no decision. A signed-in owner answers with
  // the buttons. Anyone can copy the matching shell command.
  //
  // It reconciles by request instead of rebuilding: a row in use (needRowInUse)
  // is kept exactly as it is across any number of updates, however its payload
  // changed, and a row is rebuilt only when it is not in use, or removed only
  // when its request is gone (answered elsewhere or expired).
  function renderNeeds(d, host = document.getElementById("bd-needs"), onAnswered, opts = {}) {
    const plain = !!(opts && opts.plain);
    const ns = d.needs_you || [];
    host.hidden = ns.length === 0;
    if (!ns.length) { host.replaceChildren(); return; }
    let head = host.querySelector(":scope > h2");
    if (!head) {
      head = el("h2");
      host.prepend(head);
    }
    // The count is of what waits on a choice; the reports keep their own.
    const asks = ns.filter((n) => !n.report);
    head.textContent = "Needs you (" + asks.length + ")";
    // Where the list stands for the Needs you box, it says urgent as the box does.
    if (plain && asks.length) head.append(" ", el("span", "sev", "urgent"));
    const existing = new Set(host.querySelectorAll(":scope > .bd-need"));
    const groups = new Map();
    for (const n of asks) {
      const name = n.outpost || "local";
      if (!groups.has(name)) groups.set(name, []);
      groups.get(name).push(n);
    }
    const isRow = (r, n) => r.dataset.outpost === (n.outpost || "local") &&
      (r.dataset.needId === (n.id || n.short) || (!r.dataset.needId && r.dataset.need === n.short));
    for (const r of existing) if (!asks.some((n) => isRow(r, n))) { existing.delete(r); r.remove(); }
    // A heading that says the same stays the same element: replacing its sign-in
    // link between press and release would lose the click.
    const heads = new Set(host.querySelectorAll(":scope > .need-host"));
    let ref = head;
    const place = (heading) => {
      const same = [...heads].find((h) => h.isEqualNode(heading));
      heads.delete(same);
      // A heading that is gone or changed leaves first, so the next one need not move.
      for (let h; same && (h = ref.nextElementSibling) !== same && heads.delete(h);) h.remove();
      if (!same || ref.nextElementSibling !== same) ref.after(same || heading);
      ref = same || heading;
    };
    for (const [name, items] of groups) {
      // A combined view supplies each console's own mount and permission.
      // Never apply one console's capability to a different outpost.
      const source = Object.hasOwn(d.outposts || {}, name) && d.outposts[name];
      const path = source ? source.mount : !d.outposts && groups.size === 1 ? base.pathname : null;
      const mount = typeof path === "string" && path.startsWith("/") && URL.canParse(path, base)
        ? new URL(path, base) : null;
      const reachable = mount && mount.origin === base.origin && mount.pathname === path && path.endsWith("/");
      const canAnswer = reachable && (source ? source.can_answer : d.can_answer);
      // phone marks one that may only read: no sign-in there can answer.
      const phone = source ? source.phone : d.phone;
      const onComputer = () => el("span", "meta need-phone", "This phone can read these requests. Answer them on your computer.");
      const showHeading = !(plain && name === "local" && groups.size === 1);
      if (showHeading) {
        const heading = el("h3", "need-host", name === "local" ? "This outpost" : name);
        if (reachable && phone && !canAnswer) heading.append(onComputer());
        else if (reachable && !canAnswer) {
          const login = el("a", "btn", "Sign in as the host owner");
          const dest = new URL("login", mount);
          if (host.id === "bd-needs") dest.searchParams.set("next", "/sprint/#needs");
          login.href = dest;
          heading.append(login);
        }
        place(heading);
      } else if (reachable && !canAnswer) {
        const heading = el("h3", "need-host");
        if (phone) heading.append(onComputer());
        else {
          const login = el("a", "btn", "Sign in to answer");
          login.href = new URL("login", mount);
          heading.append(login);
        }
        place(heading);
      }
      for (const n of items) {
        const row = [...existing].find((r) => isRow(r, n));
        if (row && reachable && row.dataset.mount === mount.href &&
            !!row.querySelector("textarea") === !!canAnswer && needRowInUse(row)) {
          existing.delete(row);
          ref = row;
          continue;
        }
        const fresh = needEl(n, canAnswer, onAnswered, false, mount, plain);
        fresh.dataset.outpost = name;
        if (reachable) fresh.dataset.mount = mount.href;
        if (row?.querySelector("details[open]") && fresh.querySelector("details")) fresh.querySelector("details").open = true;
        if (row) { existing.delete(row); row.remove(); } // or the next heading would have to move
        ref.after(fresh);
        ref = fresh;
      }
    }
    for (const gone of [...existing, ...heads]) gone.remove();
    // Clear-all is local to this board and cannot cover a combined feed.
    const reports = ns.filter((n) => n.report);
    const local = reports.every(n => !n.outpost || d.outposts?.[n.outpost]?.mount === base.pathname);
    renderReports(reports, local && d.can_answer, host, onAnswered);
    showLeftCard(host);
  }

  // renderReports draws the reports that need no decision as one group after
  // the requests that wait on a choice: folded, with their count, and for the
  // signed-in owner one button that clears them. The rows fold; the button
  // does not, so the owner need not open the reports to clear them. A refresh
  // never changes the group under the reader — an open fold is being read, and
  // so is one under the pointer or the keyboard — except for its count. The
  // reader's own clear asks for the change.
  function renderReports(reports, canAnswer, host, onAnswered) {
    let group = host.querySelector(":scope > .bd-reports");
    const fold = group ? group.querySelector("details") : null;
    const kept = !!group && Date.now() >= clearAskedUntil &&
      (!!fold && fold.open || (canAnswer && needRowInUse(group)));
    if (!reports.length) {
      if (group && !kept) group.remove();
      return;
    }
    if (!group) {
      group = el("div", "bd-reports");
      host.append(group);
    }
    if (kept) {
      group.querySelector("summary .reports-count").textContent = "Reports (" + reports.length + ")";
      const effect = group.querySelector(":scope > .acts .effect");
      if (effect) effect.textContent = clearEffect(reports.length);
      return;
    }
    group.replaceChildren();
    const details = el("details");
    const summary = el("summary");
    // Not the class "count": the page's stylesheet makes that an unread badge.
    summary.append(el("span", "reports-count", "Reports (" + reports.length + ")"), el("span", "meta", "need no answer"));
    const rows = el("div", "bd-report-rows");
    for (const n of reports) rows.append(needEl(n, false, onAnswered, true));
    details.append(summary, rows);
    group.append(details);
    if (!canAnswer) return;
    const clear = el("button", "btn", "Clear all reports");
    clear.type = "button";
    clear.addEventListener("click", () => clearReports(group, clear, onAnswered));
    const acts = el("div", "acts");
    const line = el("div", "decline");
    // A real space, not only the gap of the layout: the text is read and copied too.
    line.append(clear, document.createTextNode(" "), el("span", "meta effect", clearEffect(reports.length)));
    acts.append(line);
    group.append(acts);
  }

  function clearEffect(count) {
    return "marks " + count + " reports as seen; answers no approval or decision";
  }

  // clearAskedUntil is when the reader's clear stops asking for the group to
  // be replaced. It lasts from the click, not from the answer: the change may
  // reach the card before the clear's own response does, and any group built
  // meanwhile stands under the same ask.
  let clearAskedUntil = 0;

  async function clearReports(group, btn, onAnswered) {
    clearAskedUntil = Date.now() + 10000;
    btn.disabled = true;
    const r = await fetch(url("/needs/reports/clear"), { method: "POST" })
      .catch((e) => ({ ok: false, json: async () => ({ error: String(e) }) }));
    const body = await r.json().catch(() => ({}));
    if (!r.ok || body.error) {
      // What could not be cleared stays on the card under the reader, with
      // the reason beside the button.
      clearAskedUntil = 0;
      const msg = el("span", "meta", (body.cleared ? "Cleared " + body.cleared + ". " : "") +
        "Not cleared: " + (body.error || ("HTTP " + r.status)));
      msg.setAttribute("role", "alert");
      btn.parentElement.append(msg);
      btn.disabled = false;
      return;
    }
    onAnswered?.(); // live feeds already deliver the change as a diff
  }

  function waitEl(n, mount = base) {
    const box = el("div", "bd-need");
    box.dataset.need = n.short;
    box.dataset.key = "need:" + (n.id || n.short);
    if (n.id) box.dataset.needId = n.id;
    const title = el("div", "t");
    title.append(el("strong", null, n.title));
    box.append(title);
    if (n.description && n.wait_kind !== "signin" && n.wait_kind !== "quiet") {
      // Not .meta/.what: the chat alert hides those for its one line, and
      // the question is the line's substance, not its metadata.
      box.append(el("div", "wait-q", n.description));
    }
    const acts = el("div", "acts");
    if (n.wait_kind === "unwatched") {
      const link = el("a", "btn", "Open Team");
      link.href = new URL("team/", mount || base).href;
      acts.append(link);
      box.append(acts);
      return box;
    }
    if (n.wait_kind === "member") {
      const link = el("a", "btn", "Open chat");
      const dest = new URL("today/", mount || base);
      dest.searchParams.set("seat", "window:" + n.session_key);
      link.href = dest.href;
      acts.append(link);
      box.append(acts);
      return box;
    }
    if (n.wait_kind === "stuck") {
      if (n.restart_name) {
        const restart = el("button", "btn", "Restart");
        restart.type = "button";
        restart.dataset.waitRestart = n.restart_name;
        restart.addEventListener("click", async () => {
          restart.disabled = true;
          const r = await fetch(new URL("api/team/action", mount || base).href, {
            method: "POST",
            credentials: "same-origin",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ name: n.restart_name, action: "restart" }),
          }).catch((e) => ({ ok: false, json: async () => ({ error: String(e) }) }));
          const body = await r.json().catch(() => ({}));
          if (!r.ok) {
            const msg = el("span", "meta", body.error || "Could not restart right now.");
            msg.setAttribute("role", "alert");
            acts.append(msg);
            restart.disabled = false;
            return;
          }
          restart.textContent = "Restarting…";
        });
        acts.append(restart);
      }
      if (n.session_key) {
        const open = el("button", "btn", "Open terminal");
        open.type = "button";
        open.dataset.waitOpen = n.session_key;
        open.addEventListener("click", () => {
          const dest = new URL("today/", mount || base);
          try { sessionStorage.setItem("today.wait." + dest.pathname, n.session_key); } catch {}
          location.assign(dest);
        });
        acts.append(open);
      }
      box.append(acts);
      return box;
    }
    const open = el("button", "btn", "Open terminal");
    open.type = "button";
    open.dataset.waitOpen = n.session_key || "";
    open.addEventListener("click", () => {
      // Inside the Today chat the button opens that agent's terminal in
      // place; on the board it goes to Today, where the terminal lives.
      if (open.closest("#today-chat-card")) {
        document.dispatchEvent(new CustomEvent("today-wait-open", { detail: { session: n.session_key || "" } }));
        return;
      }
      const dest = new URL("today/", mount || base);
      try { sessionStorage.setItem("today.wait." + dest.pathname, n.session_key); } catch {}
      location.assign(dest);
    });
    if (n.wait_kind === "signin") {
      acts.append(el("span", "wait-q", "A sign-in is needed. Answer it at its terminal."));
    }
    acts.append(open);
    box.append(acts);
    return box;
  }

  function needEl(n, canAnswer, onAnswered, report = false, mount = base, plain = false) {
    if (n.wait_kind) return waitEl(n, mount);
    const box = el("div", "bd-need" + (report ? " report" : ""));
    box.dataset.need = n.short;
    box.dataset.key = "need:" + (n.id || n.short);
    if (n.id) box.dataset.needId = n.id;
    const title = el("div", "t");
    title.append(el("strong", null, n.kind + ": "), document.createTextNode(n.description || n.title));
    box.append(title);
    if (n.full_text) {
      const detail = el("details");
      detail.append(el("summary", null, "Full request"), el("p", null, n.full_text));
      box.append(detail);
    }
    const meta = el("div", "meta");
    const addBit = (text) => {
      if (meta.childNodes.length) meta.append(document.createTextNode(" · "));
      meta.append(document.createTextNode(text));
    };
    addBit(n.state);
    addBit(n.urgency);
    addBit(dur(n.age_seconds) ? "asked " + dur(n.age_seconds) + " ago" : "asked just now");
    if (n.deadline) addBit("due " + new Date(n.deadline).toLocaleString());
    if (!n.description && n.sprint) addBit("sprint " + n.sprint);
    if (n.from) {
      if (!n.description) addBit("from " + (n.from_label || n.from));
    }
    if (n.risk && n.risk.length) addBit("risk " + n.risk.join(", "));
    if (n.precedent) addBit("recommended by " + n.precedent);
    box.append(meta);
    if (n.reporting_chain?.length) box.append(el("div", "meta", "Chain: " + n.reporting_chain.join(" → ")));
    if (n.routing_history?.length) box.append(el("div", "meta", n.routing_history.join(" · ")));
    if (n.refs && n.refs.length) box.append(el("div", "meta", "belongs to: " + n.refs.join(", ")));
    const opts = n.options || [];
    // What happens, in the request's own words: the effect it declares and
    // what it may cost. An option's sentence says what choosing it does. A
    // requester who gave none of that is quoted as such, and the person is
    // offered to ask.
    const shown = (list) => list.map((f) => [f.name, f.value, f.unit].filter((x) => x !== undefined && x !== "").join(" ")).join(" · ");
    const facts = [];
    if (n.effects && n.effects.length) facts.push("Effect: " + n.effects.join(", "));
    if (n.fields && n.fields.length) {
      const cost = n.fields.filter((f) => /^(cost|price|amount)$/i.test(f.name || ""));
      const other = n.fields.filter((f) => !cost.includes(f));
      if (cost.length) facts.push("Cost: " + cost.map((f) => [f.value, f.unit].filter((x) => x !== undefined && x !== "").join(" ")).join(" · ") +
        (other.length ? " · declares " + shown(other) : ""));
      else facts.push("Declares: " + shown(other));
    }
    const hasDetails = facts.length > 0 || opts.some((o) => o.name);
    const acts = el("div", "acts");
    // An answer names the key that an agent's advice and `bashy approve show`
    // name, then its sentence. The default comes first and is marked at the
    // start, where it is read before the sentence and not after it; an option
    // that is only recommended is marked so.
    const isDefault = (o) => !!o.id && o.id === n.default;
    const isRecommended = (o) => !!o.id && o.id === n.recommend;
    const mark = (o) => (isDefault(o) ? "Default" : isRecommended(o) ? "Recommended" : "");
    const rank = (o) => (isDefault(o) ? 0 : isRecommended(o) ? 1 : 2);
    const ranked = [...opts].sort((a, b) => rank(a) - rank(b));
    const optionParts = (o) => plain ? [
      ...(o.name ? [el("span", "name", o.name)] : (o.id ? [el("span", "name", o.id)] : [])),
      ...(mark(o) ? [el("span", "mark", mark(o))] : []),
      ...(isDefault(o) && n.deadline ? [el("span", "note", "nothing is chosen until you answer")] : []),
    ] : [
      ...(mark(o) ? [el("span", "mark", mark(o) + ":")] : []),
      ...(o.id ? [el("span", "key", o.id)] : []),
      // Nothing applies the default by itself: past its deadline the request waits.
      ...(isDefault(o) && n.deadline ? [el("span", "note", "nothing is chosen until you answer")] : []),
      ...(o.name ? [el("span", "name", o.name)] : []),
    ];
    const optionLabel = (o) => optionParts(o).map((p) => p.textContent).join(" ");
    for (const text of facts) box.append(el("div", "meta what", text));
    // 'from AGENT' is who to talk to about this request. An unknown asker gets
    // no control: there is nobody to address.
    if (n.from) {
      const words = "Discuss with " + (n.from_label || n.from);
      const chat = conversationLink("dm", n.from, words);
      chat.classList.add("btn", "discuss");
      chat.append(el("span", null, words));
      talkTo(chat, n, mount);
      const talk = el("div", "talk");
      talk.append(chat);
      box.append(talk);
    }
    // A report needs no answer: there is nothing to choose and nothing to sign in for.
    if (report) return box;
    if (!hasDetails) {
      const none = el("div", "meta what", "The agent gave no details");
      if (n.from) none.append(document.createTextNode(" "), askBack(n, mount));
      acts.append(none);
    }
    if (canAnswer) {
      // The reason goes with every answer, so it comes before them all, not
      // after decline as if it were decline's own.
      const reason = el("textarea");
      reason.rows = 3;
      reason.setAttribute("aria-label", "Reason for " + n.title);
      // Typed words also outlast the page: the chat and back, or a reload.
      const draftKey = "need.reason." + (n.id || n.short);
      reason.value = keep(draftKey) || "";
      reason.addEventListener("input", () => { keep(draftKey, reason.value); grow(reason); });
      reason.addEventListener("focus", () => grow(reason));
      if (reason.value) new ResizeObserver((_, watch) => {
        if (reason.clientHeight) { watch.disconnect(); grow(reason); }
      }).observe(reason);
      const why = el("label", "reason");
      why.append(el("span", "meta", "Reason (optional), sent with any answer"), reason);
      acts.append(why);
      const send = async (verdict, option, btn) => {
        btn.disabled = true;
        const r = await fetch(new URL("api/sprint/needs/" + encodeURIComponent(n.id), mount), {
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
        keep(draftKey, "");
        onAnswered?.(); // live feeds already deliver the change as a diff
      };
      for (const o of ranked) {
        const b = el("button", "btn opt" + (mark(o) ? " rec" : ""));
        b.type = "button";
        if (n.steward_relay) b.disabled = true;
        b.append(...optionParts(o).flatMap((p, i) => (i ? [document.createTextNode(" "), p] : [p])));
        b.addEventListener("click", () => send(n.steward_question && o.id === "deny" ? "deny" : "allow", o.id, b));
        acts.append(b);
      }
      if (!opts.length) {
        // With no options the answer is a yes or a no to this very request;
        // each says so.
        const yes = el("button", "btn rec", n.kind === "info" ? "Acknowledge" : "Allow");
        yes.type = "button";
        if (n.steward_relay) yes.disabled = true;
        yes.addEventListener("click", () => send("allow", "", yes));
        const plain = el("div", "plain");
        plain.append(yes, document.createTextNode(" "),
          el("span", "meta", n.kind === "info" ? "the agent is told you have read this" : "yes to: " + n.title));
        acts.append(plain);
      }
      // Decline is not a third answer beside the others: it stands apart on
      // its own line and says what it does. In plain mode, omit "Decline all"
      // when a plain no/deny option is already among the choices.
      const hasPlainNo = opts.some((o) => /^(deny|no)$/i.test(o.id || "") || /^(deny|no|decline)\b/i.test(o.name || ""));
      if (!(plain && hasPlainNo) || n.steward_relay) {
        const decline = el("div", "decline");
        const no = el("button", "btn", opts.length ? "Decline all" : "Deny");
        no.type = "button";
        no.addEventListener("click", () => send("deny", "", no));
        decline.append(no, document.createTextNode(" "),
          el("span", "meta", opts.length ? "no to all: none of the options is chosen" : "no to: " + n.title));
        acts.append(decline);
      }
    } else {
      if (opts.length) acts.append(el("span", "meta", ranked.map(optionLabel).join(" · ")));
    }
    box.append(acts);
    if (n.answer && !plain) {
      const command = el("div", "command");
      command.append(el("code", null, n.answer), copyButton(n.answer));
      box.append(command);
    }
    return box;
  }

  function closeStream() {
    stream?.close();
    stream = null;
  }
  function openStream() {
    if (stream || !subscribers.size || document.hidden || document.querySelector("#bd-page")) return;
    stream = new EventSource(url("/stream"));
    stream.addEventListener("snapshot", e => publish(JSON.parse(e.data).board));
    stream.addEventListener("diff", () => publish());
    stream.onerror = () => publish();
  }
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) closeStream();
    else openStream();
  });
  window.addEventListener("pagehide", closeStream);

  window.bashyBoard = {
    el, dur, agentBadge, badgeLegend, agentName, conversationLink, meetHref, renderNeeds,
    publish,
    showCounts(counts) {
      const line = document.getElementById('page-counts');
      if (!counts) return;
      const n = (value, word) => value + ' ' + word + (value === 1 ? '' : 's');
      if (line) {
        line.textContent = [n(counts.agents, 'agent') + ' live', n(counts.sessions, 'session'),
          n(counts.doing, 'sprint') + ' in Doing', n(counts.managers, 'sprint') + ' with a live manager'].join(' · ');
        line.hidden = false;
      }
      const pulse = document.getElementById('top-stats') || document.getElementById('today-status');
      if (pulse) {
        if (customElements.get('bashy-pulse')) pulse.pageCounts = counts;
        else customElements.whenDefined('bashy-pulse').then(() => { pulse.pageCounts = counts; });
      }
    },
    rows(board, id) {
      const panel = board.panels?.find(p => p.id === id);
      return (panel?.rows || []).map((row, n) => Object.assign(Object.fromEntries(
        panel.columns.map((name, i) => [name.toLowerCase(), row[i] ?? ""])),
        panel.badges?.[n] && {badge: panel.badges[n]}));
    },
    subscribe(callback) {
      subscribers.add(callback);
      if (current) callback(current);
      openStream();
      return () => {
        subscribers.delete(callback);
        if (!subscribers.size) closeStream();
      };
    }
  };
  // Brief, Sprint and Team use the same board snapshot for live identities.
  // The Today record can be older; Team's pool rows also include idle members.
  // Subscribe after pulse.js has registered its setter, avoiding an own property
  // on an element that has not yet been upgraded.
  document.addEventListener('DOMContentLoaded', () => {
    // This link is injected only when the server permits the Sprint panel.
    // A Today-only or Team-only paired device must not request its stream.
    if (!document.getElementById('needs-btn')) return;
    if (document.getElementById('page-counts') || document.getElementById('today-status')) {
      window.bashyBoard.subscribe(board => window.bashyBoard.showCounts(board.page_counts));
    }
  });
})();
