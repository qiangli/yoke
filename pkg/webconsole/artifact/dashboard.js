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
    .bd-need .reason input { flex: 1 1 12rem; }
    .bd-need .what { margin-top: .15rem; }
    .bd-need .opt .note { display: block; font-weight: 400; font-size: .78rem; color: var(--muted-foreground); }
    .bd-need code { font-size: .78rem; }
    .bd-need .conversation-link svg { width: 1rem; height: 1rem; }
    .bd-needs .bd-reports { margin-top: .5rem; border-top: 1px solid var(--border); padding-top: .45rem; }
    .bd-reports summary { cursor: pointer; }
    .bd-reports summary .meta { margin-left: .4rem; }
    .bd-reports .bd-need { border-top: 0; padding: .35rem 0; }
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

  // askBack offers to ask the requester what happens: the same 1:1 chat the
  // card links to beside the asker's name, as a control with words on it.
  function askBack(n) {
    const a = el("a", "btn ask-back", "Ask " + (n.from_label || n.from) + " for details");
    a.href = conversationLink("dm", n.from, "").href;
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
    const input = row.querySelector("input[type=text]");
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
            !!row.querySelector("input") === !!canAnswer && needRowInUse(row)) {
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

  // A terminal wait (today-chat A-190..A-194) rides the same list with
  // its own row: the question as text, its choices as buttons, and for
  // the shapes that must never be answered here — a permission question,
  // a sign-in, a long quiet — only the terminal. Answering posts to the
  // same endpoint; the server reads the screen again before it types.
  function waitEl(n, canAnswer, onAnswered, mount = base) {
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
    const fail = (msg) => {
      const note = el("span", "meta", "Not answered: " + msg);
      note.setAttribute("role", "alert");
      acts.append(note);
    };
    const send = async (body, btn) => {
      btn.disabled = true;
      const r = await fetch(new URL("api/sprint/needs/" + encodeURIComponent(n.id), mount), {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      }).catch((e) => ({ ok: false, json: async () => ({ error: String(e) }) }));
      if (!r.ok) {
        const b = await r.json().catch(() => ({}));
        fail(b.error || ("HTTP " + r.status));
        btn.disabled = false;
        return;
      }
      onAnswered?.();
    };
    if (n.wait_kind === "signin") {
      acts.append(el("span", "wait-q", "A sign-in is needed. Answer it at its terminal."), open);
    } else if (n.wait_kind === "permission" || n.wait_kind === "quiet") {
      acts.append(open);
    } else if (canAnswer && n.wait_kind === "free") {
      const input = el("input");
      input.type = "text";
      input.setAttribute("aria-label", "Answer for " + n.title);
      const go = el("button", "btn rec", "Send");
      go.type = "button";
      go.addEventListener("click", () => send({ verdict: "allow", text: input.value }, go));
      const line = el("div", "plain");
      line.append(input, go);
      acts.append(line);
    } else if (canAnswer) {
      for (const o of n.options || []) {
        const b = el("button", "btn opt", o.name || o.id);
        b.type = "button";
        b.addEventListener("click", () => send({ verdict: "allow", option: o.id }, b));
        acts.append(b);
      }
    } else if ((n.options || []).length) {
      acts.append(el("span", "wait-q", (n.options || []).map((o) => o.name || o.id).join(" · ")));
    }
    box.append(acts);
    return box;
  }

  function needEl(n, canAnswer, onAnswered, report = false, mount = base, plain = false) {
    if (n.wait_kind) return waitEl(n, canAnswer, onAnswered, mount);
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
      // The same 1:1 chat link the sprint card puts beside its manager's name,
      // here beside the asker: 'from AGENT' is who to talk to about this request.
      // An unknown asker (no from) gets no link — there is nobody to address.
      meta.append(conversationLink("dm", n.from, "Chat 1:1 with " + (n.from_label || n.from)));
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
    // A report needs no answer: there is nothing to choose and nothing to sign in for.
    if (report) return box;
    if (!hasDetails) {
      const none = el("div", "meta what", "The agent gave no details");
      if (n.from) none.append(document.createTextNode(" "), askBack(n));
      acts.append(none);
    }
    if (canAnswer) {
      // The reason goes with every answer, so it comes before them all, not
      // after decline as if it were decline's own.
      const reason = el("input");
      reason.type = "text";
      reason.setAttribute("aria-label", "Reason for " + n.title);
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
        onAnswered?.(); // live feeds already deliver the change as a diff
      };
      for (const o of ranked) {
        const b = el("button", "btn opt" + (mark(o) ? " rec" : ""));
        b.type = "button";
        b.append(...optionParts(o).flatMap((p, i) => (i ? [document.createTextNode(" "), p] : [p])));
        b.addEventListener("click", () => send("allow", o.id, b));
        acts.append(b);
      }
      if (!opts.length) {
        // With no options the answer is a yes or a no to this very request;
        // each says so.
        const yes = el("button", "btn rec", n.kind === "info" ? "Acknowledge" : "Allow");
        yes.type = "button";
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
      if (!(plain && hasPlainNo)) {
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
