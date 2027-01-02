// The message board page.
//
// A full browser page like the terminal, not a pane inside the launcher, and
// its <base href> is the LAUNCHER's — so "api/mb" and "./" resolve correctly at
// / on loopback and under outpost's /matrix/h/<host>/app/<name>/ prefix alike.
//
// The board is PUBLIC BY CONSTRUCTION and this page reads it as a whole. What it
// deliberately does NOT do is advance anybody's cursor: `seen_seq` only draws
// the "unread for me" line. A page that marked posts read would eat an agent's
// mail every time somebody opened a tab.
const url = (p) => new URL(p, document.baseURI);

// Theme follows the launcher's saved preference so the pages match.
try {
  const cfg = JSON.parse(localStorage.getItem("bashy.apps.config") || "{}");
  if (cfg.theme && cfg.theme !== "system") document.documentElement.setAttribute("data-theme", cfg.theme);
} catch (_) {}

const $ = (id) => document.getElementById(id);
const el = (tag, cls, text) => {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined) n.textContent = text;
  return n;
};

const MAX_BODY = 1024;

// Message text: plain text, with web and bashy:// addresses drawn as links by
// the one shared function (chat_link.js), the same as in Chat.
function linked(node, text) {
  if (window.bashyLinkText) window.bashyLinkText(node, text);
  else node.textContent = text == null ? "" : String(text);
  return node;
}
const state = { posts: [], high: 0, reader: "", seen: 0, matched: 0, facets: "", members: [], membersStamp: "[]", teamDenied: false };

// ---- filters live in the hash, so a filtered board is a link -----------------

function readHash() {
  const p = new URLSearchParams(location.hash.replace(/^#/, ""));
  return {
    from: p.get("from") || "",
    to: p.get("to") || "",
    topic: p.get("topic") || "",
    q: p.get("q") || "",
    unread: p.get("unread") === "1",
  };
}

function writeHash(f) {
  const p = new URLSearchParams();
  for (const k of ["from", "to", "topic", "q"]) if (f[k]) p.set(k, f[k]);
  if (f.unread) p.set("unread", "1");
  const s = p.toString();
  const next = s ? "#" + s : "#";
  // With its own path: the page's <base> would turn "#…" alone into Apps' address.
  if (location.hash !== next) history.replaceState(null, "", location.pathname + location.search + next);
}

function query(f, extra) {
  const p = new URLSearchParams();
  for (const k of ["from", "to", "topic", "q"]) if (f[k]) p.set(k, f[k]);
  if (f.unread) p.set("unread", "1");
  for (const k in extra || {}) p.set(k, extra[k]);
  return p.toString();
}

// ---- rendering ---------------------------------------------------------------

function when(at) {
  const d = new Date(at);
  if (isNaN(d)) return at || "";
  return d.toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
}

function postEl(p) {
  const card = el("article", "mb-post");
  if (p.directed) card.classList.add("directed");
  if (p.seq > state.seen) card.classList.add("fresh");

  const head = el("header");
  head.append(el("span", "seq", "#" + p.seq));
  head.append(el("span", "from", p.from));
  head.append(el("span", "arrow", "→"));
  head.append(el("span", "to", p.to || "all"));
  if (p.topic && p.topic !== "mb") {
    const t = el("button", "topic", p.topic);
    t.type = "button";
    t.title = "filter to this topic";
    t.addEventListener("click", (e) => {
      e.stopPropagation();
      $("f-topic").value = p.topic;
      apply();
    });
    head.append(t);
  }
  if (p.mode === "any") head.append(el("span", "tag", "offer"));
  head.append(el("span", "spacer"));
  head.append(el("time", "at", when(p.at)));
  const chat = window.bashyChatLink?.(p.from, state.members);
  if (chat) head.append(chat);
  card.append(head);

  card.append(linked(el("p", "body"), p.body));

  const receipt = el("div", "receipt");
  receipt.hidden = true;
  card.append(receipt);

  // Receipts are one file read per post on the server, so they are fetched only
  // for the post somebody actually asked about.
  card.addEventListener("click", async () => {
    receipt.hidden = !receipt.hidden;
    if (receipt.hidden || receipt.dataset.loaded) return;
    receipt.textContent = "reading receipts…";
    try {
      const r = await fetch(url("api/mb/" + p.seq + "/viewers")).then((x) => x.json());
      const bits = [];
      if (r.holder) bits.push("claimed by " + r.holder);
      bits.push(r.viewers && r.viewers.length ? "read by " + r.viewers.join(", ") : "no reader has recorded a view");
      receipt.textContent = bits.join(" · ");
      receipt.dataset.loaded = "1";
    } catch (_) {
      receipt.textContent = "receipts unavailable";
    }
  });
  return card;
}

function renderList() {
  const host = $("mb-list");
  if (!state.posts.length) {
    host.replaceChildren(el("p", "empty", "Nothing on the board matches."));
    return;
  }
  host.replaceChildren(...state.posts.map(postEl));
}

// `want` comes from the HASH, never from the element. The options do not exist
// until the first response lands, so a select whose value was set at init from
// a linked-to filter silently reverts to "anyone" — the data would be filtered
// and the control would say it was not.
function fillSelect(sel, facets, want) {
  const cur = want || "";
  const first = sel.firstElementChild.cloneNode(true);
  sel.replaceChildren(first);
  for (const f of facets) {
    const o = el("option", null, f.name + " (" + f.count + ")");
    o.value = f.name;
    sel.append(o);
  }
  sel.value = cur;
  // A filter naming something no longer on the board would silently match
  // nothing; keep it selectable rather than dropping it without saying so.
  if (sel.value !== cur && cur) {
    const o = el("option", null, cur + " (0)");
    o.value = cur;
    sel.append(o);
    sel.value = cur;
  }
}

// A selector audience ("band 4 · tool ycode") and the broadcast pseudo-name
// ("all") describe a set, not an address: offering them as send targets would
// invite a post that resolves to nothing.
const addressable = (n) => n && n !== "all" && !n.includes("·") && !/^band /.test(n);

function renderMeta(d) {
  state.reader = d.reader;
  state.seen = d.seen_seq;
  $("mb-who").textContent = "signing as " + d.reader;

  // Facets are rebuilt only when they actually changed. A poll every five
  // seconds that replaced the options unconditionally would close an open
  // dropdown under the reader's cursor.
  const f = readHash();
  const stamp = JSON.stringify(d.facets) + "|" + JSON.stringify(f);
  if (stamp !== state.facets) {
    state.facets = stamp;
    fillSelect($("f-from"), d.facets.from, f.from);
    fillSelect($("f-to"), d.facets.to, f.to);
    fillSelect($("f-topic"), d.facets.topic, f.topic);

    const names = new Set();
    for (const f of d.facets.from) if (addressable(f.name)) names.add(f.name);
    for (const f of d.facets.to) if (addressable(f.name)) names.add(f.name);
    names.delete(d.reader);
    $("mb-agents").replaceChildren(...[...names].sort().map((n) => {
      const o = el("option"); o.value = n; return o;
    }));

    const topics = new Set(d.concerns);
    for (const f of d.facets.topic) topics.add(f.name);
    $("mb-topics").replaceChildren(...[...topics].map((n) => {
      const o = el("option"); o.value = n; return o;
    }));
  }

  // The count describes WHAT IS ON SCREEN, never the last response. An
  // incremental poll matches only the posts newer than the cursor, so reading
  // `matched` here printed "0 of 283 posts" over a full screen of them five
  // seconds after load.
  const shown = state.posts.length;
  const unread = Math.max(0, d.high_seq - d.seen_seq);
  const parts = [];
  parts.push(state.matched > shown
    ? shown + " of " + state.matched + " matching"
    : shown + " post" + (shown === 1 ? "" : "s"));
  if (state.matched !== d.total) parts.push(d.total + " on the board");
  if (unread) parts.push(unread + " since you last read");
  $("mb-count").textContent = parts.join(" · ");

  const declared = d.declared && d.declared.length ? d.declared.join(", ") : "none";
  $("mb-foot").textContent =
    "The live board only — posts are archived after " + d.retention_days +
    " days and `bashy mb --history` is the full record. Your declared concerns: " + declared + ".";
}

// ---- loading -----------------------------------------------------------------

let inflight = null;

function setMembers(next) {
  const stamp = JSON.stringify(next.map((m) => [m.name, m.nick, m.window, m.agent_key, m.one_shot]));
  if (stamp === state.membersStamp) return false;
  state.membersStamp = stamp;
  state.members = next;
  return true;
}

async function loadTeam() {
  if (state.teamDenied) return false;
  try {
    const r = await fetch(url("api/team"), { cache: "no-store", credentials: "same-origin" });
    if (r.status === 401 || r.status === 403) {
      state.teamDenied = true;
      return setMembers([]);
    }
    if (!r.ok) return setMembers([]);
    const d = await r.json();
    return setMembers(Array.isArray(d.members) ? d.members : []);
  } catch (_) {
    return false;
  }
}

async function load(full) {
  const f = readHash();
  if (inflight) return;
  const qs = query(f, full ? {} : { since: state.high });
  inflight = Promise.all([
    fetch(url("api/mb?" + qs)).then((r) => r.json()),
    loadTeam(),
  ]);
  let d, teamChanged;
  try {
    [d, teamChanged] = await inflight;
  } catch (_) {
    return;
  } finally {
    inflight = null;
  }
  if (d.error) return;

  if (full) {
    state.posts = d.posts;
    // `matched` counts what the FILTER matched, which only a full load asks.
    state.matched = d.matched;
  } else if (d.posts.length) {
    state.matched += d.posts.length;
    // The board is append-only and seq is monotonic, so new posts are simply
    // the newer ones — no merge, no dedupe.
    state.posts = d.posts.concat(state.posts);
  }
  state.high = d.high_seq;
  renderMeta(d);
  if (full || d.posts.length || teamChanged) renderList();
}

function apply() {
  writeHash({
    from: $("f-from").value,
    to: $("f-to").value,
    topic: $("f-topic").value,
    q: $("f-q").value.trim(),
    unread: $("f-unread").checked,
  });
  reload();
}

// reload drops everything derived from the old filter. state.high must go too:
// leaving it would make the next poll ask for posts newer than a sequence the
// new filter never fetched, and the first screen would come back empty.
function reload() {
  state.posts = [];
  state.high = 0;
  state.matched = 0;
  load(true);
}

// A filtered board is meant to be a LINK, so the hash has to be live: pasting
// one into an open tab, or pressing Back, must re-filter. apply() uses
// replaceState, which fires no hashchange, so this cannot loop.
function onHashChange() {
  syncControls(readHash());
  reload();
}

function syncControls(f) {
  $("f-q").value = f.q;
  $("f-unread").checked = f.unread;
  // The selects are filled from the hash in renderMeta, once their options
  // exist; forcing a refill is what makes that happen on a hash change.
  state.facets = "";
}

// ---- the composer ------------------------------------------------------------

const bytes = (s) => new TextEncoder().encode(s).length;

function countBody() {
  const n = bytes($("c-body").value);
  const c = $("c-count");
  c.textContent = n + " / " + MAX_BODY + " bytes";
  c.classList.toggle("over", n > MAX_BODY);
  $("c-send").disabled = n === 0 || n > MAX_BODY;
}

async function send(e) {
  e.preventDefault();
  const body = $("c-body").value;
  if (!body.trim() || bytes(body) > MAX_BODY) return;
  const out = $("c-result");
  out.className = "";
  out.textContent = "posting…";
  $("c-send").disabled = true;
  try {
    const res = await fetch(url("api/mb"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ to: $("c-to").value.trim(), topic: $("c-topic").value.trim(), body }),
    });
    const d = await res.json();
    if (!res.ok) {
      out.className = "bad";
      // The board's own refusal, near misses and all — it names what would
      // have worked, which a generic "failed" cannot.
      out.textContent = d.error || "post refused";
      return;
    }
    $("c-body").value = "";
    // A SendResult is already the board's delivery truth. Keep every recipient
    // beside its canonical state and the transport's own reason: reducing this
    // to unique state names loses who is waiting (and why) on a group send.
    const r = d.result || {};
    out.className = "ok";
    out.replaceChildren(document.createTextNode("#" + r.seq + " to " + r.label));
    for (const delivery of r.deliveries || []) {
      const line = [delivery.to, delivery.state, delivery.reason].filter(Boolean).join(" · ");
      if (!line) continue;
      out.append(document.createElement("br"), el("span", "delivery", line));
    }
    await load(false);
  } catch (_) {
    out.className = "bad";
    out.textContent = "the console did not answer";
  } finally {
    countBody();
  }
}

// ---- conversations -----------------------------------------------------------
//
// The owner's conversations, drawn from the same record as
// `bashy meet conversations --json`. Every title and name is set as text,
// never as HTML. Selecting a row continues that exact chat in Today; an
// ended direct chat is read here, without a composer.

const cv = { list: [], stamp: "", chosen: false, editing: false, phone: false };
let cvTimer = null, cvEpoch = 0;

function scheduleConversations() {
  clearTimeout(cvTimer);
  // On a paired phone poll at most every 4s so removal clears within 5s (A-268);
  // desktop keeps its 5s interval.
  cvTimer = setTimeout(() => {
    if ($("mb-conversations").hidden || document.hidden) return scheduleConversations();
    loadConversations();
  }, cv.phone ? 4000 : 5000);
}

function postFilterInHash() {
  const f = readHash();
  return !!(f.from || f.to || f.topic || f.q || f.unread);
}

function showTab(name, remember) {
  const posts = name === "posts";
  $("tab-posts").setAttribute("aria-selected", String(posts));
  $("tab-conversations").setAttribute("aria-selected", String(!posts));
  $("tab-posts").tabIndex = posts ? 0 : -1;
  $("tab-conversations").tabIndex = posts ? -1 : 0;
  $("mb-posts").hidden = !posts;
  $("mb-conversations").hidden = posts;
  $("mb-foot").hidden = !posts;
  if (remember) {
    cv.chosen = true;
    try { sessionStorage.setItem("mb.tab", name); } catch (_) {}
  }
  if (!posts) loadConversations();
}

function recipientsText(c) {
  let who = (c.recipients || []).join(", ");
  if ((c.cc || []).length) who += (who ? " · " : "") + "Cc " + c.cc.join(", ");
  return who;
}

// Opening a conversation ends its bold on every device of the owner: the
// mark is kept on the computer, not in this browser.
function markRead(c) {
  if (!c.unread) return;
  c.unread = false;
  fetch(url("api/today/conversations/read"), {
    method: "POST", credentials: "same-origin", keepalive: true,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ id: c.id }),
  }).catch(() => {});
}

function continueConversation(c) {
  location.href = url("today/?conversation=" + encodeURIComponent(c.id)).href;
}

function conversationRow(c) {
  const row = el("article", "cv-row" + (c.unread ? " unread" : ""));
  row.dataset.conversation = c.id;
  const open = el("button", "cv-open");
  open.type = "button";
  open.append(el("span", "cv-title", c.title), el("span", "cv-who", recipientsText(c)));
  open.title = c.title;
  if (c.unread) open.append(el("span", "cv-unread", "Unread"));
  open.addEventListener("click", () => {
    markRead(c);
    return c.closed && c.kind === "direct" ? readClosed(c) : continueConversation(c);
  });
  const side = el("span", "cv-side");
  if (c.closed) side.append(el("span", "cv-closed", "Closed"));
  side.append(el("time", "cv-at", when(c.last_activity)));
  side.lastChild.dateTime = c.last_activity || "";
  // Rename needs the write right; the server says so with the list.
  if (cv.canWrite) {
    const rename = el("button", "cv-rename", "Rename");
    rename.type = "button";
    rename.setAttribute("aria-label", "Rename " + c.title);
    rename.addEventListener("click", () => editTitle(row, c));
    side.append(rename);
  }
  row.append(open, side);
  return row;
}

// Rename changes only the owner's local title: no message, order or ID
// changes and nothing is sent. An empty title brings back the automatic one.
function editTitle(row, c) {
  if (row.querySelector(".cv-edit")) return;
  const form = el("form", "cv-edit");
  const input = el("input");
  input.value = c.title;
  input.maxLength = 80;
  input.setAttribute("aria-label", "Title");
  const save = el("button", "btn primary", "Save");
  save.type = "submit";
  const cancel = el("button", "btn", "Cancel");
  cancel.type = "button";
  const note = el("span", "cv-who");
  form.append(input, save, cancel, note);
  const close = () => { form.remove(); cv.editing = false; drawConversations(true); };
  cancel.addEventListener("click", close);
  input.addEventListener("keydown", (e) => { if (e.key === "Escape") close(); });
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    save.disabled = true;
    const res = await fetch(url("api/today/conversations/title"), {
      method: "POST", credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: c.id, title: input.value }),
    }).catch(() => null);
    const d = res ? await res.json().catch(() => ({})) : {};
    save.disabled = false;
    if (!res || !res.ok) {
      note.textContent = d.error || "The title was not saved.";
      return;
    }
    cv.list = cv.list.map((x) => (x.id === c.id ? d.conversation : x));
    close();
  });
  cv.editing = true;
  row.append(form);
  input.focus();
  input.select();
}

function drawConversations(force) {
  const list = $("cv-list");
  const stamp = JSON.stringify(cv.list);
  if (cv.editing || (!force && stamp === cv.stamp && list.childElementCount)) return;
  cv.stamp = stamp;
  if (!cv.list.length) {
    list.replaceChildren(el("p", "empty", "No conversations on this computer yet."));
    return;
  }
  list.replaceChildren(...cv.list.map(conversationRow));
}

async function loadConversations() {
  const n = ++cvEpoch;
  clearTimeout(cvTimer);
  try {
    const res = await fetch(url("api/today/conversations"), { cache: "no-store", credentials: "same-origin" });
    const d = await res.json().catch(() => ({}));
    if (n !== cvEpoch) return;
    if (!res.ok) {
      // Access ended (A-268): no title stays on the page.
      cv.list = [];
      cv.stamp = "";
      cv.canWrite = false;
      cv.editing = false;
      $("cv-list").replaceChildren();
      $("cv-read").replaceChildren();
      $("cv-read").hidden = true;
      $("cv-list").hidden = false;
      // Whoever may not see conversations here gets the board as before,
      // unless they chose the tab themselves.
      if (res.status === 403 && !cv.chosen) return showTab("posts", false);
      $("cv-list").replaceChildren(el("p", "empty", d.error || "Conversations are not available here."));
      return;
    }
    cv.phone = d.phone === true;
    cv.list = Array.isArray(d.conversations) ? d.conversations : [];
    const canWrite = d.chat_write === true;
    const changed = canWrite !== cv.canWrite;
    cv.canWrite = canWrite;
    drawConversations(changed);
  } catch (_) {
    if (n !== cvEpoch) return;
    $("cv-list").replaceChildren(el("p", "empty", "The console did not answer."));
  } finally {
    if (n === cvEpoch) scheduleConversations();
  }
}

async function readClosed(c) {
  const box = $("cv-read");
  const res = await fetch(url("api/today/conversations/open?id=" + encodeURIComponent(c.id)), { cache: "no-store", credentials: "same-origin" }).catch(() => null);
  const d = res ? await res.json().catch(() => ({})) : {};
  if (!res || !res.ok) {
    $("cv-list").prepend(el("p", "empty", d.error || "This conversation is not available."));
    return;
  }
  const conv = d.conversation || c;
  const back = el("button", "btn", "All conversations");
  back.type = "button";
  back.addEventListener("click", () => { box.hidden = true; $("cv-list").hidden = false; loadConversations(); });
  const head = el("header");
  head.append(back, el("h2", "", conv.title), el("span", "cv-closed", "Closed"));
  const msgs = (d.messages || []).map((m) => {
    const b = el("div", "cv-msg" + (m.role === "owner" ? " own" : ""));
    b.append(el("div", "who", (m.speaker || "") + " · " + when(m.ts)), linked(el("p", "text"), m.text));
    return b;
  });
  box.replaceChildren(head, el("div", "cv-who", recipientsText(conv)), ...msgs);
  $("cv-list").hidden = true;
  box.hidden = false;
}

// ---- wiring ------------------------------------------------------------------

function init() {
  let tab = "conversations";
  try { tab = sessionStorage.getItem("mb.tab") || tab; } catch (_) {}
  // A filtered board link opens Posts; a reload keeps the tab chosen.
  let reload = false;
  try { reload = performance.getEntriesByType("navigation")[0]?.type === "reload"; } catch (_) {}
  if (postFilterInHash() && !reload) tab = "posts";
  $("tab-posts").addEventListener("click", () => showTab("posts", true));
  $("tab-conversations").addEventListener("click", () => showTab("conversations", true));
  addEventListener("hashchange", () => { if (postFilterInHash()) showTab("posts", false); });
  showTab(tab, false);
  if (tab === "posts") scheduleConversations();
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden && cv.phone && !$("mb-conversations").hidden) loadConversations();
  });

  syncControls(readHash());
  addEventListener("hashchange", onHashChange);

  for (const id of ["f-from", "f-to", "f-topic", "f-unread"]) $(id).addEventListener("change", apply);
  let t = null;
  $("f-q").addEventListener("input", () => { clearTimeout(t); t = setTimeout(apply, 200); });
  $("f-clear").addEventListener("click", () => {
    for (const id of ["f-from", "f-to", "f-topic", "f-q"]) $(id).value = "";
    $("f-unread").checked = false;
    apply();
  });

  $("c-body").addEventListener("input", countBody);
  window.bashyRefuseFiles?.($("c-body"), (text) => { $("c-result").textContent = text; });
  $("c-body").addEventListener("keydown", (e) => {
    if ((e.metaKey || e.ctrlKey) && e.key === "Enter") $("mb-composer").requestSubmit();
  });
  $("mb-composer").addEventListener("submit", send);
  countBody();

  load(true);
  // The same 5s cadence the launcher polls at. The log is append-only with a
  // monotonic seq, so a quiet poll carries no posts at all.
  setInterval(() => load(false), 5000);
}

init();
