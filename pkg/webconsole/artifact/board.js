// The steward board page.
//
// A full browser page like the terminal and the message board, and its
// <base href> is the LAUNCHER's, so "api/sprint" and "./" resolve correctly at /
// on loopback and under outpost's /matrix/h/<host>/app/<name>/ prefix alike.
//
// READ-ONLY FOR WORK. `board` is the one work verb the atlas marks
// CapReadOnly — it reports across the machine but never starts, merges, or
// kills work — so this page has no work action anywhere on it. In particular it
// must never touch a sprint lease: a browser tab left open would otherwise look
// like a working conductor. Its one write is the human's answer to a "needs
// you" request (renderNeeds), which the server accepts only from a signed-in
// owner and which touches no sprint, lease or run.
// "Show private" (on by default, remembered in this browser, shared with the
// Team page). Off, every read of the sprint record asks the SERVER for the
// public view: nothing private reaches this page to be hidden here. It is a
// view for showing the page, not an access right.
const SHOW_PRIVATE_STORE = "bashy.showPrivate";
const showPrivate = () => {
  try { return localStorage.getItem(SHOW_PRIVATE_STORE) !== "0"; } catch (_) { return true; }
};
if (!showPrivate()) document.documentElement.dataset.publicOnly = "1";
const url = (p) => {
  const u = new URL(p, document.baseURI);
  if (!showPrivate() && String(p).startsWith("api/sprint")) u.searchParams.set("public_only", "1");
  return u;
};

try {
  const cfg = JSON.parse(localStorage.getItem("bashy.apps.config") || "{}");
  if (cfg.theme && cfg.theme !== "system") document.documentElement.setAttribute("data-theme", cfg.theme);
} catch (_) {}

const $ = (id) => document.getElementById(id);
const { el, dur, conversationLink, meetHref, renderNeeds } = window.bashyBoard;

// state is what a refresh must NOT throw away. The page re-renders every 15s
// with replaceChildren, so anything a reader opened lives here or it collapses
// under them mid-read: `open` is the panels, `stories`/`cont` are a sprint
// card's two disclosures, and `story` is the one story whose body is showing.
const state = { all: false, open: {}, stories: {}, cont: {}, story: {}, runs: [], runbook: "", dutyTab: "all", dutyTool: "", dutyBand: "", dutyCost: false, dutyAgentOpen: {}, filter: null, data: null };

// The Runs and Leaderboard sections collapse through the same idiom as the
// panels — a bd-panel-head button over a bd-panel-body — and the same state.open,
// keyed "sec:<name>". Unlike a panel they default OPEN (an absent key is open, so
// an upgrade never empties a board), and only a deliberate collapse is written to
// localStorage so it survives a reload. Storage throws in a private window; the
// page then just renders open.
const SECTION_STORE = "bashy.board.sections";

function restoreSections() {
  try {
    const saved = JSON.parse(localStorage.getItem(SECTION_STORE) || "{}");
    for (const k of Object.keys(saved)) if (saved[k] === false) state.open["sec:" + k] = false;
  } catch (_) {}
}

function saveSections(names) {
  try {
    const out = {};
    for (const k of names) if (state.open["sec:" + k] === false) out[k] = false;
    localStorage.setItem(SECTION_STORE, JSON.stringify(out));
  } catch (_) {}
}

// mountSections builds each toggle ONCE, at init — never from load() — so the
// 15s refresh cannot drop a keyboard user's focus, and collapsing never gates
// loading: the render functions keep filling a hidden body.
function mountSections() {
  const secs = [...document.querySelectorAll(".bd-sec")];
  const names = secs.map((sec) => sec.id.replace(/^bd-sec-/, ""));
  restoreSections();
  for (const sec of secs) {
    const name = sec.id.replace(/^bd-sec-/, "");
    const body = sec.querySelector(":scope > .bd-panel-body");
    const h = el("button", "bd-panel-head");
    h.type = "button";
    h.setAttribute("aria-controls", body.id);
    const chev = el("span", "chev", "▾");
    chev.setAttribute("aria-hidden", "true");
    h.append(chev, el("span", "t", sec.dataset.title), el("span", "spacer"), el("span", "n"));
    const apply = () => {
      const open = state.open["sec:" + name] !== false;
      body.hidden = !open;
      h.setAttribute("aria-expanded", String(open));
    };
    h.addEventListener("click", () => {
      state.open["sec:" + name] = body.hidden;
      apply();
      saveSections(names);
    });
    apply();
    sec.insertBefore(h, body);
  }
}

// setSectionCount is the number beside a section's title, so a collapsed
// section still says how much it is hiding.
function setSectionCount(name, text) {
  const n = document.querySelector("#bd-sec-" + name + " > .bd-panel-head .n");
  if (n) n.textContent = text;
}

// writeHash mirrors the two things a reader can deep-link into the URL: the
// history toggle and the open runbook. Keep it the one writer so a reload
// lands the reader where they were.
function writeHash() {
  const q = new URLSearchParams();
  if (state.all) q.set("all", "1");
  if (state.runbook) q.set("runbook", state.runbook);
  filterToParams(state.filter, q);
  const h = q.toString();
  // A bare "#..." resolves against <base href> (the launcher root, or the cloud
  // proxy prefix), which would move the page off /sprint/ and a reload would
  // land on Apps. Anchor to the page's own path and query instead. No bare "#":
  // it means "top of the page" and also scrolls the page that holds this one.
  history.replaceState(null, "", location.pathname + location.search + (h ? "#" + h : ""));
}

// ---- sprint filter -----------------------------------------------------------
//
// The filter bar narrows the SPRINTS section client-side, over the payload the
// page holds: no server state and — like everything else here — no lease.
// Facets are DERIVED from the loaded sprints (an epic that no sprint carries is
// not offered), except that the column facet always offers "done" and choosing
// it loads history (?all=1) when history is not already loaded.
//
// Selection model: each facet is either null (= everything shown by default, so
// a value that appears tomorrow is shown tomorrow) or a Set of the values to
// show. Facets combine as AND; values within a facet as OR. The absent value
// ("(no epic)", "(unclaimed)", "(no gate)") is the empty string internally and
// a real member of its facet, because "which sprints have nobody?" is one of
// the questions the bar is for.
const FILTER_STORE = "bashy.board.filter";
const DONE_COL = "done";

// FACETS is the shape of the bar: one entry per checkbox group, each naming the
// URL/storage key, the heading, how to read the value off a sprint, and what to
// call the empty value. Order is display order.
const FACETS = [
  { key: "epic", title: "epic", none: "(no epic)", of: (sp) => sp.epic || "" },
  { key: "col", title: "column", none: "(no column)", of: (sp) => sp.column || "" },
  { key: "mgr", title: "manager", none: "(unclaimed)", of: (sp) => currentManager(sp) },
  { key: "gate", title: "gate", none: "(no gate)", of: (sp) => sp.gate_state || "" },
];

function defaultFilter() {
  const f = { stale: false, q: "" };
  for (const fc of FACETS) f[fc.key] = null;
  return f;
}

function filterIsDefault(f) {
  return !f.stale && !f.q && FACETS.every((fc) => f[fc.key] === null);
}

function filterWantsDone(f) {
  return Boolean(f && f.col !== null && f.col.has(DONE_COL));
}

function wantAll() {
  return state.all || filterWantsDone(state.filter);
}

// filterToParams / filterFromParams are the ONE codec, shared by the URL hash
// and localStorage, so a link and a reload restore the same view. A facet is
// written as repeated keys (epic=a&epic=b) and every value travels EXACTLY as
// it is: URLSearchParams escapes it on the way out and restores it on the way
// in, so no character is reserved and no sentinel can collide with a real
// name. The absent value is the empty string in the state and the empty
// string on the wire (epic=), and the one selection with no value to write —
// "none", the empty Set — rides its own key (none=epic). So "no selection"
// (key absent), "the absent value" (epic=), "nothing" (none=epic) and an epic
// literally named "_" (epic=_) are four different strings, and each reads
// back to the Set it was written from.
const NONE_KEY = "none";

function filterToParams(f, q) {
  if (!f) return q;
  for (const fc of FACETS) {
    const sel = f[fc.key];
    if (sel === null) continue;
    if (!sel.size) { q.append(NONE_KEY, fc.key); continue; }
    for (const v of [...sel].sort()) q.append(fc.key, v);
  }
  if (f.stale) q.set("stale", "1");
  if (f.q) q.set("q", f.q);
  return q;
}

// A none= mark beside values for the same facet is not a contradiction: it
// says "this facet is selected", and the values say which — so the Set is the
// values, and only an empty one is "none".
function filterFromParams(q) {
  const f = defaultFilter();
  let any = false;
  const none = new Set(q.getAll(NONE_KEY));
  for (const fc of FACETS) {
    if (!q.has(fc.key) && !none.has(fc.key)) continue;
    any = true;
    f[fc.key] = new Set(q.getAll(fc.key));
  }
  if (q.get("stale") === "1") { f.stale = true; any = true; }
  if (q.get("q")) { f.q = q.get("q"); any = true; }
  return any ? f : null;
}

// restoreFilter: the URL wins (it is what a shared link carries), then the
// viewer's last choice, then the defaults. Storage throws in a private window
// and is simply skipped.
function restoreFilter(params) {
  let f = filterFromParams(params);
  if (!f) {
    try {
      const saved = localStorage.getItem(FILTER_STORE);
      if (saved) f = filterFromParams(new URLSearchParams(saved));
    } catch (_) {}
  }
  state.filter = f || defaultFilter();
}

function saveFilter() {
  try {
    if (filterIsDefault(state.filter)) localStorage.removeItem(FILTER_STORE);
    else localStorage.setItem(FILTER_STORE, filterToParams(state.filter, new URLSearchParams()).toString());
  } catch (_) {}
}

// setFilter is the one writer: it persists, mirrors the hash, re-renders the
// sprints from the payload in hand, and switches the transport when choosing or
// clearing "done" changes whether history must be loaded.
function setFilter(mutate) {
  mutate(state.filter);
  saveFilter();
  writeHash();
  if (state.data) renderSprints(state.data);
  syncTransport();
}

// facetValues counts each value of one facet over the loaded sprints, sorted
// by name with the absent value first so "(unclaimed)" is never lost mid-list.
// The column facet always offers "done", counting any hidden finished sprints
// from sprint_total while history is off so a reader can choose done directly.
function facetValues(fc, sps, d) {
  const counts = new Map();
  for (const sp of sps) {
    const v = fc.of(sp);
    counts.set(v, (counts.get(v) || 0) + 1);
  }
  if (fc.key === "col") {
    const hidden = d && !d.all ? Math.max(0, (d.sprint_total || 0) - sps.length) : 0;
    counts.set(DONE_COL, (counts.get(DONE_COL) || 0) + hidden);
  }
  return [...counts.keys()].sort((a, b) => (a === "" ? -1 : b === "" ? 1 : a.localeCompare(b)))
    .map((v) => ({ value: v, count: counts.get(v) }));
}

function sprintMatchesText(sp, q) {
  if (!q) return true;
  const needle = q.toLowerCase().replace(/^#/, "");
  if (!needle) return true;
  return String(sp.id).includes(needle) || String(sp.title || "").toLowerCase().includes(needle);
}

// sprintMatches is the AND across facets; a facet selection is OR within.
// With no column filter and "include history" off, done sprints stay hidden
// even while a prior history snapshot is being replaced.
function sprintMatches(sp, f) {
  if (!state.all && f.col === null && (sp.column || "") === DONE_COL) return false;
  for (const fc of FACETS) {
    const sel = f[fc.key];
    if (sel !== null && !sel.has(fc.of(sp))) return false;
  }
  if (f.stale && !sp.lease_stale) return false;
  return sprintMatchesText(sp, f.q);
}

// activeFilterNames lists the facets that are actually narrowing, so an empty
// result can say which to clear rather than just that it is empty.
function activeFilterNames(f) {
  const names = FACETS.filter((fc) => f[fc.key] !== null).map((fc) => fc.title);
  if (f.stale) names.push("stale only");
  if (f.q) names.push("search");
  return names;
}

function facetDefaultValues(fc, values) {
  const out = new Set();
  for (const { value } of values) {
    if (fc.key === "col" && !state.all && value === DONE_COL) continue;
    out.add(value);
  }
  return out;
}

// facetGroupEl renders one checkbox group. A checkbox adds or removes its
// value; clicking the NAME beside it shows only that value — the gesture a
// reader scanning for one epic wants, without unticking the other six first.
// "all" / "none" set the whole group at once. A selection that covers every
// default value collapses back to null, so a value that appears later is not
// silently excluded by a choice that never meant to exclude it.
function facetGroupEl(fc, values) {
  const sel = state.filter[fc.key];
  const all = new Set(values.map((v) => v.value));
  const defaults = facetDefaultValues(fc, values);
  const normalise = (s) => (s.size === defaults.size && [...defaults].every((v) => s.has(v)) ? null : s);
  const g = el("fieldset", "bd-facet");
  g.dataset.facet = fc.key;
  const legend = el("legend");
  legend.append(el("span", "t", fc.title));
  const allBtn = el("button", "lnk", "all");
  allBtn.type = "button";
  allBtn.addEventListener("click", () => setFilter((f) => { f[fc.key] = normalise(new Set(all)); }));
  const noneBtn = el("button", "lnk", "none");
  noneBtn.type = "button";
  noneBtn.addEventListener("click", () => setFilter((f) => { f[fc.key] = new Set(); }));
  legend.append(allBtn, noneBtn);
  g.append(legend);
  const opts = el("div", "opts");
  for (const { value, count } of values) {
    const lab = el("label", "chk" + (value === "" ? " none" : ""));
    const box = el("input");
    box.type = "checkbox";
    box.value = value;
    box.checked = sel === null ? defaults.has(value) : sel.has(value);
    box.addEventListener("change", () => setFilter((f) => {
      const next = new Set(f[fc.key] === null ? defaults : f[fc.key]);
      if (box.checked) next.add(value); else next.delete(value);
      f[fc.key] = normalise(next);
    }));
    const name = el("span", "v", value === "" ? fc.none : value);
    name.title = "show only " + (value === "" ? fc.none : value);
    name.addEventListener("click", (e) => {
      e.preventDefault();
      setFilter((f) => { f[fc.key] = normalise(new Set([value])); });
    });
    lab.append(box, name, el("span", "n", String(count)));
    opts.append(lab);
  }
  g.append(opts);
  return g;
}

// renderFilterBar builds the bar's facet groups from the loaded sprints. The
// bar's frame — the disclosure, the search box, the stale toggle, the reset —
// is built ONCE and kept across the 15s refresh, so a reader mid-word in the
// search box is not interrupted; only the facet groups are rebuilt, and only
// when their values or counts changed.
let filterBar = null;

function filterBarEl() {
  if (filterBar) return filterBar;
  const bar = el("details", "bd-filter");
  bar.id = "bd-filter";
  // Open on a desk, collapsed on a phone — where seven rows of checkboxes
  // would push the first card below the fold.
  bar.open = !(window.matchMedia && window.matchMedia("(max-width: 46rem)").matches);
  const sum = el("summary");
  sum.append(el("span", "t", "Filter"), el("span", "state"));
  bar.append(sum);
  const body = el("div", "bd-filter-body");
  const groups = el("div", "facets");
  body.append(groups);
  const row = el("div", "row");
  const search = el("input", "inp");
  search.type = "search";
  search.id = "bd-filter-q";
  search.placeholder = "title or #number";
  search.setAttribute("aria-label", "match sprint title or number");
  search.addEventListener("input", () => setFilter((f) => { f.q = search.value.trim(); }));
  const staleLab = el("label", "chk");
  const stale = el("input");
  stale.type = "checkbox";
  stale.id = "bd-filter-stale";
  stale.addEventListener("change", () => setFilter((f) => { f.stale = stale.checked; }));
  staleLab.append(stale, document.createTextNode(" stale lease only"));
  const reset = el("button", "btn", "Reset filters");
  reset.type = "button";
  reset.id = "bd-filter-reset";
  reset.addEventListener("click", () => setFilter((f) => Object.assign(f, defaultFilter())));
  const note = el("span", "note");
  row.append(search, staleLab, reset, note);
  body.append(row);
  bar.append(body);
  filterBar = bar;
  return bar;
}

function renderFilterBar(d, sps, shown) {
  const bar = filterBarEl();
  const f = state.filter;
  const groups = bar.querySelector(".facets");
  const want = FACETS.map((fc) => ({ fc, values: facetValues(fc, sps, d) }));
  const next = [];
  for (const { fc, values } of want) {
    const sig = values.map((v) => v.value + "\u0001" + v.count).join("\u0000") + "\u0002" +
      (f[fc.key] === null ? "*" : [...f[fc.key]].sort().join("\u0000")) + "\u0003" + (state.all ? "1" : "0");
    const cur = groups.querySelector(':scope > [data-facet="' + fc.key + '"]');
    if (cur && cur.dataset.sig === sig) { next.push(cur); continue; }
    const g = facetGroupEl(fc, values);
    g.dataset.sig = sig;
    next.push(g);
  }
  groups.replaceChildren(...next);
  const search = bar.querySelector("#bd-filter-q");
  if (search.value.trim() !== f.q) search.value = f.q;
  bar.querySelector("#bd-filter-stale").checked = f.stale;
  const active = activeFilterNames(f);
  bar.querySelector("#bd-filter-reset").disabled = !active.length;
  bar.querySelector("summary .state").textContent = active.length
    ? shown + " of " + sps.length + " · " + active.join(", ")
    : "";
  bar.classList.toggle("active", active.length > 0);
  // The lanes below are RUNS, keyed by run — a run does not name its sprint in
  // the lane payload — so they do not follow this filter, and the bar says so
  // rather than letting a narrowed sprint list imply a narrowed run list.
  bar.querySelector(".note").textContent = active.length
    ? "narrows the sprint cards and their stories; the Runs lanes below are not filtered"
    : "";
}

// disclose wires a toggle button to its body and REMEMBERS the answer under
// key, so the next render restores it. Every disclosure on this page goes
// through it — the story list forgot to, which is why an opened story list
// collapsed on the next poll while the story body it was opened for stayed up.
function disclose(btn, body, bag, key) {
  const open = !!bag[key];
  body.hidden = !open;
  btn.classList.toggle("open", open);
  btn.addEventListener("click", () => {
    body.hidden = !body.hidden;
    bag[key] = !body.hidden;
    btn.classList.toggle("open", !body.hidden);
  });
}

// stateClass maps a run/sprint state onto the three things a steward is
// actually sorting for: needs me, running, finished. Anything unrecognised
// stays neutral rather than being guessed into a bucket.
const NEEDS = new Set(["submitted", "review", "failed", "blocked"]);
const LIVE = new Set(["working", "doing", "allocated", "running"]);
function stateClass(s) {
  s = (s || "").toLowerCase();
  if (NEEDS.has(s)) return "needs";
  if (LIVE.has(s)) return "live";
  if (["done", "closed", "cancelled", "canceled", "merged", "abandoned", "killed", "no-op"].includes(s)) return "past";
  return "";
}

// ---- rendering ---------------------------------------------------------------

function stat(label, value, cls) {
  const n = el("div", "bd-stat" + (cls ? " " + cls : ""));
  n.append(el("div", "v", String(value)));
  n.append(el("div", "k", label));
  return n;
}

// The draft for an EXISTING sprint that has nobody. It carries the sprint's id
// and title because the agent on the other end has neither, and it names the
// command that actually installs a manager rather than describing the goal in
// the abstract. Like every draft on this page it is EDITABLE and is never sent
// by opening the link.
function unassignedDraft(sp) {
  return "Sprint #" + sp.id + " (" + (sp.title || "untitled") +
    ") has no project manager, so nobody is accountable for it and no name can be addressed. " +
    "Help me pick a suitable agent from `bashy agents list` and install it with " +
    "`bashy sprint take " + sp.id + " --owner <agent>`.";
}

const NEW_SPRINT_DRAFT = "Create a new sprint. Help me define its title, project manager, scope, stories, acceptance criteria, and gate, then use bashy sprint to create and start it.";

// THE COUNTERPART IS CHOSEN, NOT ASSUMED, and that is the whole answer to
// "which agent does a new sprint talk to". A 1:1 needs a counterpart and a
// sprint that does not exist yet has no manager by definition — so routing to
// a steward seat or a hardcoded default would name an agent the operator never
// picked. `chat=1` opens Chat's agent PICKER and the chosen agent becomes the
// 1:1, with the draft carried into it intact. The chooser IS the 1:1 path
// here; what was wrong was the glyph in front of it.
function newSprintLink() {
  const a = conversationLink("chat", "1", "Create a new sprint: chat 1:1 with an agent");
  const target = new URL(a.href);
  target.searchParams.set("draft", NEW_SPRINT_DRAFT);
  a.href = target.href;
  a.classList.add("new-sprint-link");
  a.append(el("span", null, "New sprint"));
  return a;
}

// Work counts only. CPU, memory and disk are read once, from the general stats.
function renderSummary(d) {
  const s = d.summary || {};
  const cells = [
    stat("sprints", d.sprint_total, ""),
    stat("runs", d.run_total, ""),
    stat("needs steward", s.needs_steward, s.needs_steward ? "needs" : ""),
    stat("in flight", s.in_flight, s.in_flight ? "live" : ""),
    stat("todos", s.todos, ""),
    stat("median eta", dur(s.eta_median_seconds) || "—", ""),
  ];
  $("bd-summary").replaceChildren(...cells);

  const u = d.utilization;
  const v = $("bd-verdict");
  if (u && u.verdict) {
    v.textContent = u.verdict;
    v.className = u.verdict === "SATURATED" ? "needs" : "";
    v.title = u.reason || "";
  } else {
    v.textContent = "";
    v.title = "";
  }
}

function renderWarnings(d) {
  const host = $("bd-warnings");
  const ws = d.warnings || [];
  host.hidden = ws.length === 0;
  if (!ws.length) return;
  // A source that failed is reported, never swallowed: a board missing a whole
  // source silently looks exactly like a board with nothing in it.
  host.replaceChildren(
    el("strong", null, ws.length + " source warning" + (ws.length === 1 ? "" : "s")),
    ...ws.map((w) => el("div", "w", w)),
  );
}

// A model that is not in the catalog has a level and no word on its source.
const levelText = (r) => r.level_text || (r.band ? "L" + r.band : "");

function card(c) {
  const n = el("article", "bd-card " + stateClass(c.state));
  n.dataset.key = "card:" + (c.layer || "run") + ":" + c.id;
  const head = el("header");
  head.append(el("span", "id", "#" + c.id));
  head.append(el("span", "st", c.state || ""));
  if (c.tool) head.append(el("span", "tool", c.tool + (levelText(c) && " " + levelText(c))));
  head.append(el("span", "spacer"));
  if (c.elapsed_seconds) head.append(el("span", "t", dur(c.elapsed_seconds)));
  n.append(head);
  n.append(el("p", "label", c.label || ""));
  const meta = [];
  if (c.scope) meta.push(c.scope);
  if (c.unmerged_commits) meta.push(c.unmerged_commits + " unmerged");
  if (c.salvageable) meta.push("salvageable");
  if (c.stale) meta.push("stale");
  if (meta.length) n.append(el("div", "meta", meta.join(" · ")));
  return n;
}

// Conductors write the continuity brief as blank-line-separated paragraphs led
// by an ALL-CAPS label — STATE:, BLOCKED, NEXT ACTION:, GATES GREEN:. Sprint 84
// is 17.9 kB and nine such sections. As one <pre> that is a wall nobody reads;
// as its sections it is the status report it was written as. A short
// single-paragraph brief (most sprints) has no labels and falls through as one
// plain block, which is right for it.
const SECTION_LABEL = /^([A-Z][A-Z0-9 ,/+&()'-]{2,40}):\s*/;

function continuitySections(text) {
  return String(text || "")
    .split(/\n\s*\n/)
    .map((p) => p.trim())
    .filter(Boolean)
    .map((p) => {
      const m = SECTION_LABEL.exec(p);
      return m ? { label: m[1], body: p.slice(m[0].length) } : { label: "", body: p };
    });
}

// The linked runs are the sprint's ITEMS. They were rendered as a bare count
// ("21 runs"), which says a sprint is busy without saying what it spans — and
// sprint 82's 21 refs cross several repos, which is the useful part.
function runRefsEl(refs) {
  const wrap = el("div", "refs");
  wrap.append(el("span", "k", "runs"));
  const shown = refs.slice(0, 24);
  for (const r of shown) wrap.append(el("span", "ref", (r.repo || "?") + "#" + r.id));
  if (refs.length > shown.length) {
    wrap.append(el("span", "more", "+" + (refs.length - shown.length) + " more"));
  }
  return wrap;
}

// The RUNBOOKS a story cites are its procedure — the story carries this
// iteration's values, the runbook the reusable steps (`Runbook: [[kb:<slug>]]`
// in the body). Only kb refs of type runbook are runbooks; a cited lesson is
// not one and must not be labelled one. A dangling kb ref is shown in the
// warning colour so a typo in a slug is visible rather than silently absent.
// runbookChip is the one shape a runbook is named by on this page: the
// ring-local seq (`#12`, the handle a human types as kb:12) beside the slug.
// A slug is a sentence in kebab-case and long ones used to stretch the chip row
// across the card, so the slug is CLIPPED to a fixed width with an ellipsis
// (app.css .ref .slug) and the tooltip carries the complete kb:<slug> — hover
// to read what the chip cut off. A page written before seqs were minted has
// none and shows the slug alone.
function runbookChip(slug, seq, tip, cls) {
  const chip = el("button", "ref link rb" + (cls ? " " + cls : ""));
  chip.type = "button";
  if (seq) chip.append(el("span", "seq", "#" + seq), " ");
  const s = el("span", "slug", slug);
  chip.append(s);
  chip.title = ["kb:" + slug + (seq ? " (kb:" + seq + ")" : "")].concat(tip.filter(Boolean)).join(" — ");
  chip.addEventListener("click", () => openRunbook(slug));
  return chip;
}

function runbookRefsEl(outbound) {
  const refs = (outbound || []).filter((r) => typeof r.ref === "string" && r.ref.startsWith("kb:")
    && (r.type === "runbook" || r.status === "dangling"));
  if (!refs.length) return null;
  const wrap = el("div", "refs");
  wrap.append(el("span", "k", "runbooks"));
  for (const r of refs) {
    const slug = r.ref.slice(3);
    if (r.status === "dangling") {
      const chip = el("span", "ref needs", slug);
      chip.title = "kb:" + slug + " — not found in the tracked repos' kb";
      wrap.append(chip);
      continue;
    }
    wrap.append(runbookChip(slug, r.seq, [r.title], ""));
  }
  return wrap;
}

// The linked STORIES are what a sprint is FOR, and this page showed none of
// them: the overview payload carried sprints and runs and dropped todos
// entirely, so every card rendered as a title with no work under it. A sprint
// whose stories are invisible reads as an empty sprint.
//
// Rendered in two registers, both reusing the card's existing classes so this
// costs no CSS: an always-visible chip line (what runRefsEl does for runs, so a
// scan sees at once that a card has seven stories, not zero) and a collapsible
// list carrying each story's status, priority and title.
// A STORY BODY IS ORDINARY MARKDOWN, and it was being read as a continuity
// brief. continuitySections below splits on blank lines and treats a leading
// ALL-CAPS token before a colon as a section label — exactly right for the
// brief a conductor writes, and wrong for everything else. Pushed through it, a
// story body lost its headings, its lists and its code fences, and any
// paragraph that happened to open with capitals and a colon was silently
// relabelled. The bodies in this repo carry indented command transcripts;
// those were the worst casualties.
//
// So the two callers are separated. The card's continuity keeps the splitter.
// A story body gets this: a small block renderer, no dependency, no framework.
//
// SAFE BY CONSTRUCTION. Bodies are written by agents, so nothing here ever
// touches innerHTML — every character reaches the page as a text node. That is
// not a hardening pass bolted on afterwards; it is why this is a DOM builder
// rather than a markdown-to-HTML string.
const FENCE = /^\s*```/;
const HEADING = /^(#{1,6})\s+(.*)$/;
const BULLET = /^\s*([-*+]|\d+[.)])\s+/;

function storyBodyEl(text) {
  const host = el("div", "story-body");
  const lines = String(text || "").split("\n");
  let i = 0;
  // A block is emitted only when its shape is recognised; anything else falls
  // through to a paragraph, which is what unstructured prose should be.
  while (i < lines.length) {
    const line = lines[i];
    if (FENCE.test(line)) {
      // A FENCE IS VERBATIM to its closer, including blank lines and the
      // indentation that carries meaning inside it. An unterminated fence runs
      // to the end of the body rather than being abandoned — a truncated code
      // block is the failure this story is about.
      const buf = [];
      i++;
      while (i < lines.length && !FENCE.test(lines[i])) buf.push(lines[i++]);
      if (i < lines.length) i++;
      host.append(el("pre", "story-code", buf.join("\n")));
      continue;
    }
    const h = HEADING.exec(line);
    if (h) {
      host.append(el("div", "story-h h" + h[1].length, h[2].trim()));
      i++;
      continue;
    }
    if (BULLET.test(line)) {
      const list = el("ul", "story-list");
      while (i < lines.length && BULLET.test(lines[i])) {
        list.append(el("li", null, lines[i].replace(BULLET, "")));
        i++;
      }
      host.append(list);
      continue;
    }
    if (/^\s{4,}\S/.test(line)) {
      // An INDENTED BLOCK is a transcript. Keeping it as one <pre> preserves
      // the alignment that makes command output readable; splitting it into
      // paragraphs is what destroyed it.
      const buf = [];
      while (i < lines.length && (/^\s{4,}/.test(lines[i]) || lines[i].trim() === "")) {
        // A trailing run of blank lines belongs to the gap after the block,
        // not inside it.
        if (lines[i].trim() === "" && !/^\s{4,}\S/.test(lines[i + 1] || "")) break;
        buf.push(lines[i++]);
      }
      host.append(el("pre", "story-code", buf.join("\n")));
      continue;
    }
    if (line.trim() === "") {
      i++;
      continue;
    }
    // A PARAGRAPH is its consecutive non-blank lines, joined — markdown's own
    // rule, and the one that keeps a wrapped sentence a sentence.
    const buf = [];
    while (i < lines.length && lines[i].trim() !== "" && !FENCE.test(lines[i]) &&
           !HEADING.test(lines[i]) && !BULLET.test(lines[i]) && !/^\s{4,}\S/.test(lines[i])) {
      buf.push(lines[i].trim());
      i++;
    }
    host.append(el("p", "story-p", buf.join(" ")));
  }
  if (!host.childNodes.length) host.append(el("p", "story-p", "(no body)"));
  return host;
}

// WHO IS ACTUALLY RUNNING THIS, and the honest answer is often "cannot tell".
//
// A weave run does NOT record the story it executes — board.Run carries
// agent/model/band/state and a sprint id, board.Todo carries an assignee, and
// nothing joins them. So the only correlation available is by AGENT IDENTITY
// within the sprint, and it is reported as a correlation, never as a fact the
// records assert.
//
// Its limit is stated rather than hidden: if one agent holds two runs in the
// same sprint, which run belongs to which story is genuinely unknown, and
// saying "ambiguous" is the only truthful answer. Picking the first would be a
// guess an operator would then act on.
function runsForStory(story) {
  const who = String(story.assignee || "").trim().toLowerCase();
  if (!who) return [];
  return (state.runs || []).filter((r) =>
    String(r.agent || "").trim().toLowerCase() === who &&
    (!story.sprint || !r.sprint_id || r.sprint_id === story.sprint));
}

// workerRows renders the worker line and, when a run can be correlated, what
// that run is doing. Every branch says which of the three states it is in.
function workerRows(d) {
  const rows = [];
  const who = d.assignee && !/^(unassigned|-|none)$/i.test(d.assignee) ? d.assignee : "";
  if (!who) {
    const row = el("div", "sec");
    row.append(el("div", "sec-k", "worker"));
    row.append(el("div", "sec-v", "unassigned — nobody is working this story"));
    rows.push(row);
    return rows;
  }
  const row = el("div", "sec");
  row.append(el("div", "sec-k", "worker"));
  row.append(el("div", "sec-v", "@" + who));
  rows.push(row);

  const runs = runsForStory(d);
  const run = el("div", "sec");
  run.append(el("div", "sec-k", "run"));
  if (runs.length === 1) {
    const r = runs[0];
    const parts = [
      (r.repo || "?") + "#" + r.id,
      r.state || "",
      [r.tool, r.model].filter(Boolean).join(":"),
      levelText(r),
      r.elapsed_seconds ? dur(r.elapsed_seconds) : "",
      r.stale ? "STALE" : "",
    ].filter(Boolean);
    run.append(el("div", "sec-v " + stateClass(r.state), parts.join(" · ")));
  } else if (runs.length > 1) {
    // AMBIGUOUS, and named as such. Two runs under one agent in one sprint
    // cannot be told apart from here.
    run.append(el("div", "sec-v needs",
      runs.length + " runs held by @" + who + " in this sprint — cannot tell which is this story"));
  } else {
    // NOT A FAILURE. A story can be assigned and worked without a weave run at
    // all, and a run does not name its story, so "no run" is a report about the
    // records rather than about the work.
    run.append(el("div", "sec-v", "no run correlated — a run does not record the story it executes"));
  }
  rows.push(run);
  return rows;
}

// storyDetail fetches ONE story's full record. Cached per id for the life of
// the page: a body does not change under a reader, and a second click on the
// same story should not re-hit the host.
const storyCache = new Map();
async function storyDetail(id) {
  if (storyCache.has(id)) return storyCache.get(id);
  const p = fetch(url("api/sprint/story/" + encodeURIComponent(id)))
    .then(async (r) => {
      const d = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(d.error || "HTTP " + r.status);
      return d;
    });
  storyCache.set(id, p);
  // A failed fetch must not poison the cache — the next click should retry
  // rather than replay the error forever.
  p.catch(() => storyCache.delete(id));
  return p;
}

// openStory renders a story's detail INTO an already-visible container. It is
// the one place the page shows a body, so both entry points (a chip and a
// list row) land here and agree.
async function openStory(id, host, sprintID) {
  // Remember it. The page reloads every 15s and re-renders with
  // replaceChildren, so without this a reader's open story vanishes
  // mid-sentence — the panels already solve the same problem with state.open.
  if (sprintID) state.story[sprintID] = id;
  host.hidden = false;
  host.replaceChildren(el("div", "sec-v", "loading #" + id + " …"));
  try {
    const d = await storyDetail(id);
    const rows = [];
    // "unassigned" is todo's placeholder for "nobody", so rendering it as
    // "@unassigned" invents a person. An absent owner shows as nothing.
    const owner = d.assignee && !/^(unassigned|-|none)$/i.test(d.assignee) ? "@" + d.assignee : "";
    const meta = [d.status, d.priority, owner,
      d.sprint ? "sprint #" + d.sprint : "", d.scope]
      .filter(Boolean).join(" · ");
    const head = el("div", "sec");
    head.append(el("div", "sec-k " + stateClass(d.status), "#" + (d.seq || d.id)));
    head.append(el("div", "sec-v", d.title || ""));
    rows.push(head);
    if (meta) {
      const m = el("div", "sec");
      m.append(el("div", "sec-k", "meta"));
      m.append(el("div", "sec-v", meta));
      rows.push(m);
    }
    rows.push(...workerRows(d));
    const rb = runbookRefsEl(d.outbound);
    if (rb) rows.push(rb);
    // THE BODY, whole and in its own shape. Never truncated — a long record
    // scrolls inside its pane, because a detail view that quietly stops
    // mid-sentence is the defect class this page exists to report on.
    rows.push(storyBodyEl(d.body));
    host.replaceChildren(...rows);
  } catch (e) {
    // Name the failure. A detail pane that silently shows nothing is the same
    // defect class this board is meant to report on.
    const row = el("div", "sec");
    row.append(el("div", "sec-k needs", "error"));
    row.append(el("div", "sec-v", String(e.message || e)));
    host.replaceChildren(row);
  }
}

function storiesEl(stories, detailHost, sprintID) {
  const wrap = el("div", "refs");
  wrap.append(el("span", "k", "stories"));
  const shown = stories.slice(0, 24);
  for (const t of shown) {
    // A button, not a span: a thing that responds to a click has to be
    // reachable by keyboard and announce itself as activatable.
    const stage = storyStage(t);
    const chip = el("button", "ref link stage-" + stage + " " + STAGE_CLASS[stage],
      "#" + (t.number || t.id));
    chip.type = "button";
    chip.dataset.key = "story:" + t.id;
    // The tooltip names the stage AND its evidence, so a colour never has to be
    // decoded from memory.
    chip.title = [t.priority, stage, t.assignee ? "@" + t.assignee : "", t.title]
      .filter(Boolean).join(" · ");
    chip.addEventListener("click", () => openStory(t.id, detailHost, sprintID));
    wrap.append(chip);
  }
  if (stories.length > shown.length) {
    wrap.append(el("span", "more", "+" + (stories.length - shown.length) + " more"));
  }
  return wrap;
}

// A STORY HAS STAGES, and the card knew only two of them. storyIsClosed sorted
// every story into done-or-not, so one with a worker on it right now rendered
// identically to one nobody had touched — and "what is actually moving?" is the
// question a scan of this board is asking.
//
// Five stages, each sourced from a field that actually exists. There is no
// guessing here and there deliberately cannot be: a weave run does not name the
// story it executes, so a story's worker is read from the STORY's own assignee
// and never inferred from a nearby run.
//
//   closed     done / wontfix / closed / cancelled — whatever todo.IsClosed
//                calls closed (wontfix is closed-but-not-delivered, grouped
//                here and labelled on the row, never counted as open)
//   needs      submitted / review / failed / blocked — waiting on a person
//   working    doing — someone is on it
//   assigned   named owner, not started yet
//   unstarted  nobody, nothing
function storyStage(t) {
  const st = String(t.status || "").toLowerCase();
  if (storyIsClosed(t)) return "closed";
  if (NEEDS.has(st)) return "needs";
  if (LIVE.has(st)) return "working";
  return t.assignee ? "assigned" : "unstarted";
}

// The stage's CSS class. `needs`, `live` and `past` already exist and are
// reused rather than duplicated; the two new ones are the states the card
// could not previously express.
const STAGE_CLASS = {
  closed: "past",
  needs: "needs",
  working: "live",
  assigned: "assigned",
  unstarted: "unstarted",
};

// Closed mirrors the server counts (board finalize) and `bashy sprint show`:
// done OR wontfix, via the shared todo.IsClosed predicate. JS cannot import
// that Go predicate, so this list must stay identical to it.
function storyIsClosed(story) {
  return ["done", "wontfix", "closed", "cancelled", "canceled"].includes(String(story.status || "").toLowerCase());
}

function storyStats(sp, stories) {
  const derivedClosed = stories.filter(storyIsClosed).length;
  const total = Number.isInteger(sp.story_total) ? sp.story_total : stories.length;
  const closed = Number.isInteger(sp.story_closed) ? sp.story_closed : derivedClosed;
  const open = Number.isInteger(sp.story_open) ? sp.story_open : Math.max(0, total - closed);
  return { total, closed, open };
}

function storyListEl(sp, stories, detailHost, sprintID) {
  const stats = storyStats(sp, stories);
  const btn = el("button", "more", "stories — " + stats.open + " open · " +
    stats.closed + " closed of " + stats.total);
  btn.type = "button";
  const body = el("div", "continuity");
  const groups = [
    ["open", stories.filter((t) => !storyIsClosed(t))],
    ["closed", stories.filter(storyIsClosed)],
  ];
  for (const [label, items] of groups) {
    if (!items.length) continue;
    body.append(el("div", "story-group", label + " — " + items.length));
    for (const t of items) {
      const stage = storyStage(t);
      const row = el("button", "sec link stage-" + stage + " " + STAGE_CLASS[stage]);
      row.type = "button";
      row.dataset.key = "story:" + t.id;
      row.append(el("div", "sec-k " + STAGE_CLASS[stage],
        "#" + (t.number || t.id) + (t.priority ? " " + t.priority : "")));
      // A wontfix story is closed but delivered nothing: say so on the row,
      // so "closed" is never misread as "shipped".
      const undelivered = String(t.status || "").toLowerCase() === "wontfix" ? " — wontfix (not delivered)" : "";
      row.append(el("div", "sec-v", (t.title || "") + undelivered));
      // The worker is named on the ROW, not only in the detail: an operator
      // scanning for "who has what" should not have to open seven stories.
      if (t.assignee) row.append(el("div", "sec-who", "@" + t.assignee));
      row.addEventListener("click", () => openStory(t.id, detailHost, sprintID));
      body.append(row);
    }
  }
  disclose(btn, body, state.stories, sprintID);
  return [btn, body];
}

// A SPRINT card. The sprints are the reason this page exists — the lanes below
// are runs, and a run is the execution of one item, not the time-boxed set a
// conductor drives.
function currentManager(sp) {
  // Earlier saved snapshots have no manager_status. Only those used
  // manager as their sole contact field.
  if (sp.manager_status) return sp.manager_status === "ended" ? "" : sp.lease_holder || "";
  return sp.lease_holder || sp.conductor || sp.manager || "";
}
function sprintEl(sp, stories, readOnly = false) {
  stories = stories || [];
  const n = el("article", "bd-sprint " + stateClass(sp.column));
  n.dataset.key = "sprint:" + sp.id;
  const head = el("header");
  head.append(el("span", "id", "#" + sp.id));
  head.append(el("span", "st", sp.column || ""));
  if (sp.epic) head.append(el("span", "epic", sp.epic));
  head.append(el("span", "spacer"));
  if (sp.gate_state) {
    // The gate is the whole point of a sprint: entity.Sprint.CanConverge is
    // false without one, so its state is never decoration.
    head.append(el("span", "gate " + (sp.gate_state === "complete" ? "past" : "needs"), sp.gate_state));
  }
  // Progress belongs in the HEAD, not only on the disclosure that reveals the
  // list. Whether a sprint has three stories left or thirty is the question a
  // scan of the column is asking, and it should not cost a click per card.
  const headStats = storyStats(sp, stories || []);
  if (headStats.total) {
    const chip = el("span", "stories" + (headStats.open ? "" : " past"),
      headStats.open + " open / " + headStats.closed + " closed");
    chip.title = headStats.closed + " of " + headStats.total + " stories complete";
    head.append(chip);
  }
  n.append(head);

  // THE PLAN. A sprint's spec/handoff document is on the record — `sprint show`
  // prints it as "spec:" — and the card showed nothing, so the one document
  // that says what the sprint is FOR was invisible from the browser.
  //
  // RENDERED AS A REFERENCE, NOT AN ANCHOR, and that is the decision rather
  // than an omission. SpecRef is REPO-RELATIVE ("docs/plan.md") and a sprint
  // spans repos by definition, so there is no one root to resolve it against;
  // the Files panel is optional, scoped to home by default, and this page is
  // reached both on loopback and under outpost's /matrix/h/<host>/app/<name>/
  // prefix. An href built from any of that is a link that works on one host and
  // 404s on another, which is worse than a path — and inventing a file-serving
  // route for it is a data plane this read-only page must not grow.
  //
  // So: the path, selectable and labelled, next to the title where the reader
  // already is. A sprint with no spec gains no row at all.
  const planRow = (sp) => {
    if (!sp.spec_ref) return null;
    const row = el("div", "meta plan");
    row.append(el("span", "k", "plan"));
    const ref = el("code", "plan-ref", sp.spec_ref);
    // Selectable by click, so copying it costs one gesture and no dependency.
    ref.tabIndex = 0;
    ref.title = "The sprint's plan document, relative to its repo — select to copy";
    ref.addEventListener("click", () => {
      const sel = window.getSelection();
      const range = document.createRange();
      range.selectNodeContents(ref);
      sel.removeAllRanges();
      sel.addRange(range);
    });
    row.append(ref);
    return row;
  };

  const title = el("div", "sprint-title");
  title.append(el("p", "label", sp.title || ""));
  if (sp.meet_room_ref) {
    title.append(conversationLink(
      "room",
      sp.meet_room_ref,
      "Open sprint " + sp.id + " Meet room",
    ));
  }
  n.append(title);
  if (readOnly) {
    for (const story of stories) n.append(el("p", "meta", story.status + " · " + story.title));
    return n;
  }

  // WHO IS ACCOUNTABLE — and an UNOWNED sprint is not a sprint with one less
  // field, it is a sprint that CANNOT BE ADDRESSED. Rendering absence as
  // absence hid the single most actionable fact on the card, on the one
  // surface that sees every sprint at once.
  //
  // Three states, and they are not two: an owned sprint names its manager, a
  // STALE lease names a manager nothing is currently driving, and an unowned
  // sprint names nobody. The stale label was already here and keeps its own
  // wording — a dead conductor is not the same problem as no conductor.
  const manager = currentManager(sp);
  const meta = el("div", "meta manager" + (manager ? "" : " unassigned"));
  if (sp.manager_status === "ended") {
    meta.append(document.createTextNode("Sprint ended"));
  } else if (sp.manager_status && sp.manager_status !== "live" && manager) {
    meta.append(document.createTextNode("manager " + sp.manager_status + " · " +
      window.bashyBoard.agentName(sp.manager_badge, sp.manager_label || manager)));
  } else if (manager) {
    meta.append(document.createTextNode(
      (sp.manager_status === "live" ? "manager live · " : sp.lease_stale ? "lease STALE — " : "project manager ") + window.bashyBoard.agentName(sp.manager_badge, sp.manager_label || manager),
    ));
    if (sp.manager_badge) meta.append(window.bashyBoard.agentBadge(sp.manager_badge));
    const chat = conversationLink("dm", manager, "Chat 1:1 with " + (sp.manager_label || manager));
    // Today's chat finds the session that holds the seat now. Meet would open
    // another conversation, under the recorded name. The page carries its
    // Today link only where Today can be opened, and Today has no chat behind
    // the relay, where this page is served under a prefix.
    const today = new URL("today/", document.baseURI);
    if (today.pathname === "/today/" && document.querySelector('.page-links a[href="today/"]')) {
      today.searchParams.set("seat", "manager:" + sp.id);
      chat.href = today.href;
    }
    meta.append(chat);
  } else {
    meta.append(document.createTextNode("project manager — unassigned"));
    // The same control as New sprint, for the same reason: staffing a sprint
    // is a conversation with an agent, and the operator should not have to
    // leave the board to have it. chat=1 opens Chat's picker, so the
    // counterpart is CHOSEN rather than assumed — this sprint has no manager
    // by definition, so there is nobody to address yet.
    const a = conversationLink("chat", "1", "Assign a project manager to sprint " + sp.id);
    const target = new URL(a.href);
    target.searchParams.set("draft", unassignedDraft(sp));
    a.href = target.href;
    a.classList.add("assign-manager-link");
    meta.append(a);
  }
  n.append(meta);

  const plan = planRow(sp);
  if (plan) n.append(plan);

  const refs = sp.run_refs || [];
  if (refs.length) n.append(runRefsEl(refs));

  if (stories.length) {
    // One detail pane per card, shared by both entry points, so clicking a
    // second story replaces the first rather than stacking panes nobody closes.
    const detail = el("div", "continuity story-detail");
    detail.hidden = true;
    n.append(storiesEl(stories, detail, sp.id));
    n.append(...storyListEl(sp, stories, detail, sp.id));
    n.append(detail);
    // Re-open whatever the reader had open before the last refresh. The body
    // is cached per id, so this costs no request.
    const wasOpen = state.story[sp.id];
    if (wasOpen && stories.some((t) => t.id === wasOpen)) {
      openStory(wasOpen, detail, sp.id);
    }
  }

  const sections = continuitySections(sp.continuity);
  if (sections.length) {
    const labelled = sections.filter((x) => x.label).length;
    const btn = el("button", "more", "continuity — " +
      (labelled ? labelled + " sections" : sections.length + " note" + (sections.length === 1 ? "" : "s")));
    btn.type = "button";
    const body = el("div", "continuity");
    for (const sec of sections) {
      const row = el("div", "sec");
      if (sec.label) row.append(el("div", "sec-k", sec.label));
      row.append(el("div", "sec-v", sec.body));
      body.append(row);
    }
    disclose(btn, body, state.cont, sp.id);
    n.append(btn, body);
  }
  return n;
}

// storiesBySprint indexes the todos onto their card. A story whose sprint is 0
// is UNLINKED, which is a perfectly ordinary item — todo does not require a
// sprint — so it simply does not appear under any card.
function storiesBySprint(todos) {
  const by = new Map();
  for (const t of todos || []) {
    const id = t.sprint_id;
    if (!id) continue;
    if (!by.has(id)) by.set(id, []);
    by.get(id).push(t);
  }
  return by;
}

function renderSprints(d) {
  const host = $("bd-sprints");
  const sps = d.sprints || [];
  const by = storiesBySprint(d.todos);
  if (!state.filter) state.filter = defaultFilter();
  const shown = sps.filter((sp) => sprintMatches(sp, state.filter));
  const h = el("header");
  h.append(el("span", "t", "Sprints"));
  // "N of M sprints": N is what the filter lets through, M what the page
  // loaded; with history hidden the server's total is named too, so a reader
  // never mistakes the live slice for the whole record.
  const n = el("span", "n", shown.length + " of " + sps.length + " sprint" + (sps.length === 1 ? "" : "s") +
    (d.all || d.sprint_total === sps.length ? "" : " · " + (d.sprint_total - sps.length) + " finished hidden"));
  h.append(n);
  h.append(newSprintLink());
  renderFilterBar(d, sps, shown.length);
  const body = el("div", "cards");
  if (wantAll() && !d.all && !shown.length) {
    body.append(el("p", "empty", "Loading finished sprints…"));
  } else if (!sps.length) {
    body.append(el("p", "empty", d.all ? "No sprints." : "No sprint is open. Tick “include history” for the finished ones."));
  } else if (!shown.length) {
    const p = el("p", "empty");
    p.append(document.createTextNode("No sprint matches — clear " + activeFilterNames(state.filter).join(", ") + ". "));
    const reset = el("button", "lnk", "Reset filters");
    reset.type = "button";
    reset.addEventListener("click", () => setFilter((f) => Object.assign(f, defaultFilter())));
    p.append(reset);
    body.append(p);
  } else {
    for (const sp of shown) body.append(sprintEl(sp, by.get(sp.id)));
  }
  // The filter bar is the one child that survives the refresh (see
  // renderFilterBar): a node that is removed and re-inserted loses focus, so
  // the header and cards are replaced AROUND it rather than with it.
  const bar = filterBarEl();
  if (bar.parentNode !== host) {
    host.replaceChildren(h, bar, body);
    return;
  }
  for (const c of [...host.children]) if (c !== bar) c.remove();
  host.prepend(h);
  host.append(body);
}

function renderLanes(d) {
  const host = $("bd-lanes");
  const lanes = d.lanes || [];
  setSectionCount("runs", lanes.length ? String(lanes.reduce((n, l) => n + (l.cards || []).length, 0)) : "");
  if (!lanes.length) {
    host.replaceChildren(el("p", "empty", "No runs."));
    return;
  }
  host.replaceChildren(...lanes.map((lane) => {
    const col = el("section", "bd-lane");
    const h = el("header");
    h.append(el("span", "t", lane.title));
    h.append(el("span", "n", String((lane.cards || []).length)));
    col.append(h);
    const body = el("div", "cards");
    for (const c of lane.cards || []) body.append(card(c));
    if (lane.dropped) body.append(el("p", "dropped", "+" + lane.dropped + " more"));
    if (!(lane.cards || []).length) body.append(el("p", "empty", "empty"));
    col.append(body);
    return col;
  }));
}

function table(columns, rows) {
  const t = el("table");
  const thead = el("thead");
  const hr = el("tr");
  for (const c of columns || []) hr.append(el("th", null, c));
  thead.append(hr);
  t.append(thead);
  const tb = el("tbody");
  for (const r of rows || []) {
    const tr = el("tr");
    for (const cell of r) tr.append(el("td", null, cell));
    tb.append(tr);
  }
  t.append(tb);
  const wrap = el("div", "tw");
  wrap.append(t);
  return wrap;
}

async function loadPanelRows(p, body, more) {
  // The full row set is fetched only when a reader opens the panel. The dag
  // panel alone is 8,779 rows / 1.5 MB here; shipping that on every poll is how
  // a read panel turns into a data plane.
  more.disabled = true;
  more.textContent = "loading…";
  try {
    const d = await fetch(url("api/sprint/panel/" + encodeURIComponent(p.id) + "?limit=500")).then((r) => r.json());
    body.replaceChildren(table(d.columns, d.rows));
    if (d.row_total > (d.rows || []).length) {
      body.append(el("p", "dropped", "showing " + d.rows.length + " of " + d.row_total));
    }
    more.remove();
  } catch (_) {
    more.disabled = false;
    more.textContent = "load all — retry";
  }
}

function renderPanels(d) {
  const host = $("bd-panels");
  host.replaceChildren(...(d.panels || []).map((p) => {
    const sec = el("section", "bd-panel");
    const h = el("button", "bd-panel-head");
    h.type = "button";
    h.append(el("span", "t", p.title));
    h.append(el("span", "c", p.collapsed || ""));
    h.append(el("span", "spacer"));
    h.append(el("span", "n", p.row_total ? String(p.row_total) : ""));
    sec.append(h);

    const body = el("div", "bd-panel-body");
    body.hidden = !state.open[p.id];
    if (!p.row_total) {
      body.append(el("p", "empty", "nothing to show"));
    } else {
      body.append(table(p.columns, p.rows));
      if (p.row_total > (p.rows || []).length) {
        const more = el("button", "btn", "load all " + p.row_total);
        more.type = "button";
        more.addEventListener("click", () => loadPanelRows(p, body, more));
        body.append(more);
      }
    }
    h.addEventListener("click", () => {
      body.hidden = !body.hidden;
      state.open[p.id] = !body.hidden;
    });
    sec.append(body);
    return sec;
  }));
}

function renderMeta(d) {
  $("bd-age").textContent = d.age_seconds > 0 ? "collected " + dur(d.age_seconds) + " ago" : "just collected";
  $("bd-scope").textContent = d.all
    ? "everything, history included — " + d.sprint_total + " sprints, " + d.run_total + " runs"
    : d.sprints.length + " of " + d.sprint_total + " sprints and " +
      d.runs.length + " of " + d.run_total + " runs shown";
  if (d.bashy_hidden) $("bd-scope").textContent += " · bashy's own sprints are hidden (Apps, Settings)";
  $("bd-foot").textContent =
    d.title + " · " + d.scope + " · re-collected at most every " + dur(d.ttl_seconds) +
    " (it forks a subprocess per weave queue root, so it is not free). " +
    "This view never starts, merges, kills, or leases anything — `bashy sprint board` in a browser.";
}

// ---- loading -----------------------------------------------------------------
//
// The board shell (this page's chrome, filter bar and empty columns) is
// static HTML: it paints before any data request finishes. Data then
// arrives over ONE stream (server-sent events — see panel_board_stream.go
// for why SSE and not a WebSocket): a first snapshot, then differences
// keyed by card, story, run, sprint and request id, and the page patches
// only the nodes those keys name. On disconnect the page reconnects with
// backoff and resyncs from a fresh snapshot. If the stream cannot be
// opened at all, the existing 15s poll is the fallback — never both at
// once: polling starts only when streaming has failed, and stops the
// moment a stream opens.

let inflight = null;
let pollTimer = null;
let streamAbort = null;
let streamLive = false;
let transportAll = false;

function syncTransport() {
  if (wantAll() === transportAll) return false;
  restartTransport();
  return true;
}

function applyBoard(d) {
  d.needs_you = d.needs_you || [];
  window.bashyBoard?.showCounts(d.page_counts);
  window.bashyBoard?.publish(d);
  $("bd-loading").hidden = true;
  $("bd-page").setAttribute("aria-busy", "false");
  renderWarnings(d);
  renderNeeds(d, $("bd-needs"), () => { if (!streamLive) load(); });
  $("bd-needs-box").needs = d.needs || null;
  if (!$("bd-plan").hidden) renderTalk(d);
  renderSummary(d);
  state.runs = d.runs || [];
  state.data = d;
  renderSprints(d);
  renderRunbooks();
  renderLanes(d);
  renderDutyLeaderboard();
  renderLeaderboard();
  renderPanels(d);
  renderMeta(d);
}

async function load() {
  if (inflight) return;
  const all = wantAll();
  transportAll = all;
  const q = all ? "?all=1" : "";
  if (!state.data) {
    $("bd-loading").hidden = false;
    $("bd-page").setAttribute("aria-busy", "true");
    $("bd-summary").replaceChildren();
  }
  inflight = fetch(url("api/sprint" + q)).then((r) => {
    if (!r.ok) throw new Error("HTTP " + r.status);
    return r.json();
  });
  let d;
  try {
    d = await inflight;
    if (d.error) throw new Error(d.error);
  } catch (e) {
    if (!state.data) {
      const message = el("p", "empty", "Unable to load sprint content: " + String(e.message || e) + ". Use Refresh to try again.");
      message.setAttribute("role", "alert");
      $("bd-summary").replaceChildren(message);
    } else {
      $("bd-age").textContent = "Refresh failed — try Refresh again";
    }
    return;
  } finally {
    inflight = null;
    $("bd-loading").hidden = true;
    $("bd-page").setAttribute("aria-busy", "false");
  }
  if (all !== wantAll()) { load(); return; }
  applyBoard(d);
}

function startPolling() {
  if (pollTimer || streamLive) return;
  document.documentElement.dataset.boardTransport = "polling";
  load();
  // Half the server's TTL, as before: often enough that the age line
  // stays small, rarely enough that the poll never triggers a collect.
  pollTimer = setInterval(load, 15000);
}

function stopPolling() {
  if (pollTimer) clearInterval(pollTimer);
  pollTimer = null;
}

// nodeInUse: replacing a node that holds a focused or edited input would
// destroy what the person is typing. U1's rule for a Needs-you row — an
// edited row is never replaced — is this page's rule for every patch.
function nodeInUse(node) {
  if (!node) return false;
  const active = document.activeElement;
  if (active && node.contains(active) &&
      (active.tagName === "INPUT" || active.tagName === "TEXTAREA" || active.isContentEditable)) return true;
  for (const input of node.querySelectorAll("input[type=text], input[type=search], textarea")) {
    if (input.value !== "") return true;
  }
  return false;
}

function keyedNode(kind, key) {
  return document.querySelector('[data-key="' + kind + ":" + key + '"]');
}

// applyDiff patches only the nodes the differences name. state.data is
// updated first, so a section that must re-render (an insertion, whose
// order matters) renders from the new payload, while an in-place change
// swaps exactly one node and leaves siblings — and any focused input —
// untouched.
function applyDiff(changes) {
  if (!state.data || !changes || !changes.length) return;
  const d = state.data;
  let sprintsDirty = false, lanesDirty = false, panelsDirty = false, needsDirty = false, needsSummary = null;
  const patchSprint = (id) => {
    const sp = (d.sprints || []).find((s) => s.id === id);
    const node = keyedNode("sprint", String(id));
    if (!sp) { if (node && !nodeInUse(node)) node.remove(); return; }
    if (!node) { sprintsDirty = true; return; }
    if (nodeInUse(node)) return; // edited/focused: never replaced (U1)
    node.replaceWith(sprintEl(sp, storiesBySprint(d.todos).get(sp.id) || []));
  };
  for (const ch of changes) {
    const val = ch.value || null;
    if (ch.kind === "counts") {
      d.page_counts = val;
      window.bashyBoard?.showCounts(val);
    } else if (ch.kind === "sprint") {
      panelsDirty = true;
      d.sprints = d.sprints || [];
      const i = d.sprints.findIndex((s) => s.id === Number(ch.key));
      if (ch.op === "remove") { if (i >= 0) d.sprints.splice(i, 1); const n = keyedNode("sprint", ch.key); if (n && !nodeInUse(n)) n.remove(); else if (n) sprintsDirty = false; }
      else if (val) { if (i >= 0) d.sprints[i] = val; else d.sprints.push(val); patchSprint(val.id); }
    } else if (ch.kind === "story") {
      d.todos = d.todos || [];
      const i = d.todos.findIndex((t) => t.id === ch.key);
      if (ch.op === "remove") { if (i >= 0) d.todos.splice(i, 1); patchSprint(ch.sprint_id); }
      else if (val) { if (i >= 0) d.todos[i] = val; else d.todos.push(val); patchSprint(val.sprint_id || ch.sprint_id); }
    } else if (ch.kind === "run") {
      d.runs = d.runs || [];
      const i = d.runs.findIndex((r) => (r.repo ? r.repo + "#" + r.id : String(r.id)) === ch.key);
      if (ch.op === "remove") { if (i >= 0) d.runs.splice(i, 1); }
      else if (val) { if (i >= 0) d.runs[i] = val; else d.runs.push(val); }
      state.runs = d.runs;
      lanesDirty = true; // runs surface as lane cards; re-render that section only
    } else if (ch.kind === "card") {
      // Key is "<lane>/<layer>:<id>"; splice the new card into its lane
      // so renderLanes below renders the difference, not the old card.
      const slash = ch.key.indexOf("/");
      const lane = (d.lanes || []).find((l) => l.id === ch.key.slice(0, slash));
      if (lane) {
        lane.cards = lane.cards || [];
        const ci = lane.cards.findIndex((c) => (c.layer + ":" + c.id) === ch.key.slice(slash + 1));
        if (ch.op === "remove") { if (ci >= 0) lane.cards.splice(ci, 1); }
        else if (val) { if (ci >= 0) lane.cards[ci] = val; else lane.cards.push(val); }
      }
      lanesDirty = true;
    } else if (ch.kind === "need") {
      d.needs_you = d.needs_you || [];
      const i = d.needs_you.findIndex((n) => (n.id || n.short) === ch.key);
      if (ch.op === "remove") { if (i >= 0) d.needs_you.splice(i, 1); }
      else if (val) { if (i >= 0) d.needs_you[i] = val; else d.needs_you.push(val); }
      needsDirty = true;
    } else if (ch.kind === "needs") {
      if (val) { d.needs = val; needsSummary = val; }
    } else if (ch.kind === "panel") {
      panelsDirty = true;
    }
  }
  // Refresh the story index after mutations for any sprint patched above.
  if (needsDirty) {
    renderNeeds(d, $("bd-needs"), () => { if (!streamLive) load(); }); // reconciles per request; an in-use row survives
  }
  if (needsSummary) $("bd-needs-box").needs = needsSummary;
  if (lanesDirty) renderLanes(d);
  if (panelsDirty) window.bashyBoard?.publish();
  if (panelsDirty && !$("bd-plan").hidden) renderTalk(d);
  if (sprintsDirty) renderSprints(d);
}

// connectStream opens the one stream. It resolves true once a snapshot
// has been applied; it returns (never throws to the caller) when the
// stream ends, so the caller can decide between reconnect and fallback.
async function connectStream() {
  const ctl = new AbortController();
  streamAbort = ctl;
  const all = wantAll();
  transportAll = all;
  const q = all ? "?all=1" : "";
  const r = await fetch(url("api/sprint/stream" + q), {
    headers: { "Accept": "text/event-stream" }, signal: ctl.signal,
  });
  if (!r.ok || !r.body || !r.body.getReader) throw new Error("stream HTTP " + r.status);
  streamLive = true;
  stopPolling();
  document.documentElement.dataset.boardTransport = "streaming";
  const reader = r.body.getReader();
  const dec = new TextDecoder();
  let buf = "";
  for (;;) {
    const { done, value } = await reader.read();
    if (done || ctl.signal.aborted) break;
    buf += dec.decode(value, { stream: true });
    let cut;
    while ((cut = buf.indexOf("\n\n")) >= 0) {
      const frame = buf.slice(0, cut);
      buf = buf.slice(cut + 2);
      let type = "", data = "";
      for (const line of frame.split("\n")) {
        if (line.startsWith("event:")) type = line.slice(6).trim();
        else if (line.startsWith("data:")) data += line.slice(5).trim();
      }
      if (!data) continue; // heartbeat comment or empty frame
      let ev;
      try { ev = JSON.parse(data); } catch (_) { continue; }
      if (ctl.signal.aborted) break;
      if ((type || ev.type) === "snapshot" && ev.board) applyBoard(ev.board);
      else if ((type || ev.type) === "diff") applyDiff(ev.changes || []);
    }
  }
  streamLive = false;
}

let streamGen = 0;
function restartTransport() {
  streamGen++;
  if (streamAbort) streamAbort.abort();
  stopPolling();
  streamLive = false;
  streamLoop();
}

// streamLoop: connect, and on disconnect reconnect with backoff
// (1s, 2s, 4s, … capped at 15s); every reconnect resyncs because the
// server always opens with a snapshot. Only a failure to OPEN the
// stream at all hands over to the fallback poll.
async function streamLoop() {
  const gen = streamGen;
  let opened = false;
  let delay = 1000;
  for (;;) {
    if (gen !== streamGen) return; // superseded by restartTransport
    try {
      await connectStream();
      opened = true;
      delay = 1000; // a clean run resets the backoff
    } catch (e) {
      streamLive = false;
      if (gen !== streamGen) return;
      if (!opened) { startPolling(); return; }
      // A reconnect that cannot open is a stream that cannot be opened:
      // fall back to the poll rather than spin forever.
      if (delay > 4000) { startPolling(); return; }
    }
    if (gen !== streamGen) return;
    document.documentElement.dataset.boardTransport = "reconnecting";
    await new Promise((res) => setTimeout(res, delay));
    delay = Math.min(delay * 2, 15000);
  }
}

// renderDutyLeaderboard is the per-duty band ladder view (Story #1223):
// reads from /api/sprint/leaderboard/duty, shows code/manage/judge duty
// standings with client-side filters (vendor/tool, band) and a cost-view toggle.
// Clicking an agent row expands its rated events from /api/sprint/leaderboard/duty/agent.
async function renderDutyLeaderboard() {
  const host = $("bd-leaderboard-duty");
  if (!host || $("bd-more").hidden) return;

  let dutyQuery = "api/sprint/leaderboard/duty";
  if (state.dutyCost) dutyQuery += "?cost=1";

  let d;
  try {
    const r = await fetch(url(dutyQuery));
    d = await r.json();
    if (!r.ok) throw new Error(d.error || "HTTP " + r.status);
  } catch (e) {
    host.replaceChildren(el("p", "empty", "duty ladder unavailable — " + String(e.message || e)));
    return;
  }

  if (d.unavailable) {
    const card = el("article", "bd-sprint");
    card.append(el("div", "meta", d.unavailable));
    host.replaceChildren(card);
    return;
  }

  const duties = d.duties || {};
  const hasRows = Object.values(duties).some((rows) => (rows || []).length > 0);
  if (!hasRows) {
    host.replaceChildren(el("p", "empty", d.note || "no rated events yet — nothing to rank"));
    return;
  }

  const card = el("article", "bd-sprint");

  // Metadata / Lines header
  let metaText = "season " + (d.season || 1);
  if (d.lines) {
    const formatLine = (v) => (v != null && v > 0 ? Math.round(v) : "unfitted");
    metaText += " · lines: L3Code=" + formatLine(d.lines.L3Code) +
      " L4Code=" + formatLine(d.lines.L4Code) +
      " L4Manage=" + formatLine(d.lines.L4Manage) +
      " L5Code=" + formatLine(d.lines.L5Code) +
      " L5Manage=" + formatLine(d.lines.L5Manage) +
      " L5Judge=" + formatLine(d.lines.L5Judge);
  }
  card.append(el("div", "meta", metaText));
  if (d.provenance) card.append(el("div", "meta", d.provenance));
  if (d.note) card.append(el("div", "meta", d.note));

  // Controls bar: duty tabs, filters, cost toggle
  const ctrl = el("div", "bd-controls");

  // Duty tabs
  const tabWrap = el("span", "btn-group");
  for (const tab of ["all", "code", "manage", "judge"]) {
    const b = el("button", "btn" + (state.dutyTab === tab ? " active" : ""), tab.toUpperCase());
    b.type = "button";
    b.addEventListener("click", () => {
      state.dutyTab = tab;
      renderDutyLeaderboard();
    });
    tabWrap.append(b);
  }
  ctrl.append(tabWrap);

  // Tool / vendor filter
  const toolInput = el("input", "inp");
  toolInput.type = "text";
  toolInput.placeholder = "filter tool/vendor...";
  toolInput.value = state.dutyTool || "";
  toolInput.addEventListener("input", (e) => {
    state.dutyTool = e.target.value.toLowerCase().trim();
    renderDutyLeaderboard();
  });
  ctrl.append(toolInput);

  // Band filter
  const bandSelect = el("select", "sel");
  const optAll = el("option", null, "all bands");
  optAll.value = "";
  bandSelect.append(optAll);
  for (let b = 5; b >= 0; b--) {
    const opt = el("option", null, "L" + b);
    opt.value = String(b);
    if (state.dutyBand === String(b)) opt.selected = true;
    bandSelect.append(opt);
  }
  bandSelect.addEventListener("change", (e) => {
    state.dutyBand = e.target.value;
    renderDutyLeaderboard();
  });
  ctrl.append(bandSelect);

  // Cost view toggle
  const costLabel = el("label", "chk");
  const costChk = el("input");
  costChk.type = "checkbox";
  costChk.checked = !!state.dutyCost;
  costChk.addEventListener("change", (e) => {
    state.dutyCost = e.target.checked;
    renderDutyLeaderboard();
  });
  costLabel.append(costChk);
  costLabel.append(document.createTextNode(" cost view (informational — routing only, never promotes)"));
  ctrl.append(costLabel);

  card.append(ctrl);

  // Duty tables
  const dutyList = state.dutyTab === "all" ? ["code", "manage", "judge"] : [state.dutyTab];
  for (const duty of dutyList) {
    const rawRows = duties[duty] || [];
    const filteredRows = rawRows.filter((r) => {
      if (state.dutyTool && !(r.agent || "").toLowerCase().includes(state.dutyTool)) {
        return false;
      }
      if (state.dutyBand !== "") {
        const effective = r.provisional && r.provisional > r.band ? r.provisional : r.band;
        if (String(effective) !== state.dutyBand && String(r.band) !== state.dutyBand) {
          return false;
        }
      }
      return true;
    });

    const title = duty.toUpperCase() + (state.dutyCost ? " — rating per dollar (routing only, never promotes)" : " (by conservative rating R−2RD)");
    card.append(el("div", "story-group", title));

    if (!filteredRows.length) {
      card.append(el("p", "empty", "no matching rows"));
      continue;
    }

    const cols = state.dutyCost
      ? ["RANK", "AGENT", "R", "COST", "R/$", "BAND", "MOVE"]
      : ["RANK", "AGENT", "R", "RD", "LOWER", "EVENTS", "BAND", "MISSING", "CURRENCY", "MOVE"];

    const t = el("table");
    const thead = el("thead");
    const hr = el("tr");
    for (const c of cols) hr.append(el("th", null, c));
    thead.append(hr);
    t.append(thead);

    const tb = el("tbody");
    for (const r of filteredRows) {
      const tr = el("tr");
      tr.style.cursor = "pointer";
      tr.title = "click to view rated events";

      const rankStr = r.separable === false ? "≈" : String(r.rank);
      const eventsStr = String(r.events) + (r.established ? "*" : "");
      let bandStr = "L" + r.band;
      if (r.provisional && r.provisional > r.band) {
        bandStr = "L" + r.band + " (prov L" + r.provisional + ")";
      }

      let cells;
      if (state.dutyCost) {
        const costStr = r.cost != null ? "$" + Number(r.cost).toFixed(2) : "no cost recorded";
        const rpdStr = r.r_per_dollar != null ? Number(r.r_per_dollar).toFixed(1) : "—";
        cells = [rankStr, r.agent, String(Math.round(r.r)), costStr, rpdStr, bandStr, r.move || ""];
      } else {
        cells = [
          rankStr,
          r.agent,
          String(Math.round(r.r)),
          String(Math.round(r.rd)),
          String(Math.round(r.lower)),
          eventsStr,
          bandStr,
          (r.missing || []).join("; "),
          r.currency || "",
          r.move || ""
        ];
      }

      for (const cell of cells) tr.append(el("td", null, cell));
      tb.append(tr);

      tr.addEventListener("click", () => {
        state.dutyAgentOpen[r.agent] = !state.dutyAgentOpen[r.agent];
        renderDutyLeaderboard();
      });

      if (state.dutyAgentOpen[r.agent]) {
        const detailTr = el("tr", "duty-agent-detail");
        const detailTd = el("td");
        detailTd.colSpan = cols.length;
        detailTd.append(el("p", "meta", "loading rated events for " + r.agent + "..."));
        detailTr.append(detailTd);
        tb.append(detailTr);

        fetch(url("api/sprint/leaderboard/duty/agent?name=" + encodeURIComponent(r.agent)))
          .then((res) => res.json())
          .then((data) => {
            const evList = data.events || [];
            if (!evList.length) {
              detailTd.replaceChildren(el("p", "empty", "no rated events recorded for " + r.agent));
              return;
            }
            const evCols = ["At", "Season", "Kind", "Story", "Points", "Outcome", "Blame", "Cost"];
            const evRows = evList.map((e) => [
              (e.at || "").substring(0, 19).replace("T", " "),
              String(e.season || ""),
              String(e.kind || ""),
              String(e.story || ""),
              String(e.points != null ? e.points : ""),
              String(e.outcome != null ? e.outcome : ""),
              String(e.blame || ""),
              e.cost != null && e.cost > 0 ? "$" + Number(e.cost).toFixed(2) : ""
            ]);
            detailTd.replaceChildren(table(evCols, evRows));
          })
          .catch((err) => {
            detailTd.replaceChildren(el("p", "empty", "failed to load events: " + String(err.message || err)));
          });
      }
    }
    t.append(tb);

    const wrap = el("div", "tw");
    wrap.append(t);
    card.append(wrap);
  }

  card.append(el("div", "meta", "* established (>= 8 rated events) · ≈ inseparable from row above (overlapping rating intervals)"));
  host.replaceChildren(card);
}

// renderLeaderboard is `bashy leaderboard` as one read-only section: the
// server calls the same Compute the CLI does, so this table can never disagree
// with it. Three tiers, always shown — an empty tier says "none yet", because
// a tier that silently vanishes is indistinguishable from one that was never
// computed. Like everything on this page it writes nothing and touches no
// lease, and a fetch failure degrades to a line here without breaking the rest
// of the page.
async function renderLeaderboard() {
  const host = $("bd-leaderboard");
  if (!host || $("bd-more").hidden) return;
  let d;
  try {
    const r = await fetch(url("api/sprint/leaderboard"));
    d = await r.json();
    if (!r.ok) throw new Error(d.error || "HTTP " + r.status);
  } catch (e) {
    host.replaceChildren(el("p", "empty", "leaderboard unavailable — " + String(e.message || e)));
    return;
  }
  const card = el("article", "bd-sprint");
  card.append(el("div", "meta", d.unavailable ||
    d.records + " ledger records · " + d.agents + " agents · ranked at n>=" + d.min_samples));
  // The provenance is not decoration: without it the ranked table reads as a
  // benchmark claim, which these host-local numbers cannot carry.
  if (d.provenance) card.append(el("div", "meta", d.provenance));
  for (const tier of d.tiers || []) {
    card.append(el("div", "story-group", tier.title + (tier.note ? " — " + tier.note : "")));
    if ((tier.rows || []).length) {
      card.append(table(tier.columns, tier.rows));
    } else {
      card.append(el("p", "empty", "none yet"));
    }
  }
  if (d.pre_ledger_agents) {
    card.append(el("div", "meta", d.pre_ledger_agents +
      " agent(s) carry matrix evidence predating the run ledger — observed, never ranked (a recording gap, not a performance one)"));
  }
  host.replaceChildren(card);
}

// runbookDetail fetches ONE runbook page, cached per slug like storyDetail:
// the poll re-renders the section every 15s and must not re-read the page.
// (Server-side the read is Store.Load, never RecordOpen, for the same reason.)
const runbookCache = new Map();
async function runbookDetail(slug) {
  if (runbookCache.has(slug)) return runbookCache.get(slug);
  const p = fetch(url("api/sprint/runbook/" + encodeURIComponent(slug)))
    .then(async (r) => {
      const d = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(d.error || "HTTP " + r.status);
      return d;
    });
  runbookCache.set(slug, p);
  p.catch(() => runbookCache.delete(slug));
  return p;
}

// openRunbook renders a runbook's body into the Runbooks section's one pane.
// Both entry points — a story's runbook chip and the section's own list —
// land here, so the page has exactly one place a procedure is shown.
async function openRunbook(slug) {
  state.runbook = slug;
  writeHash();
  const host = $("bd-runbooks").querySelector(".story-detail");
  if (!host) return;
  host.hidden = false;
  host.replaceChildren(el("div", "sec-v", "loading kb:" + slug + " …"));
  try {
    const d = await runbookDetail(slug);
    const head = el("div", "sec");
    head.append(el("div", "sec-k", "kb:" + d.slug + (d.seq ? "  ·  #" + d.seq : "")));
    head.append(el("div", "sec-v", d.title || ""));
    const meta = [d.status, d.ring, (d.tags || []).join(", ")].filter(Boolean).join(" · ");
    const m = el("div", "sec");
    m.append(el("div", "sec-k", "meta"));
    m.append(el("div", "sec-v", meta));
    host.replaceChildren(head, m, storyBodyEl(d.body));
  } catch (e) {
    const row = el("div", "sec");
    row.append(el("div", "sec-k needs", "error"));
    row.append(el("div", "sec-v", String(e.message || e)));
    host.replaceChildren(row);
  }
}

// renderRunbooks is the one Runbooks section: the runbook-typed kb pages of
// every repo a live sprint tracks (plus the host ring), as chips, over one
// shared detail pane. An open runbook survives the poll because openRunbook
// is replayed from state after each render — from cache, so no refetch.
async function renderRunbooks() {
  let d;
  try {
    const r = await fetch(url("api/sprint/runbooks"));
    d = await r.json();
    if (!r.ok) throw new Error(d.error || "HTTP " + r.status);
  } catch (e) {
    $("bd-runbooks").replaceChildren(el("p", "empty", String(e.message || e)));
    return;
  }
  const rows = d.runbooks || [];
  const card = el("article", "bd-sprint");
  if (!rows.length) {
    card.append(el("p", "empty", "No runbooks — author one with: bashy kb add --type runbook"));
  } else {
    const wrap = el("div", "refs");
    wrap.append(el("span", "k", "runbooks"));
    for (const rb of rows) {
      wrap.append(runbookChip(rb.slug, rb.seq,
        [[rb.title, rb.description, rb.ring].filter(Boolean).join(" · ")],
        rb.slug === state.runbook ? "open" : ""));
    }
    card.append(wrap);
  }
  const detail = el("div", "continuity story-detail");
  detail.hidden = true;
  card.append(detail);
  $("bd-runbooks").replaceChildren(card);
  if (state.runbook) openRunbook(state.runbook);
}

// ---- planning panel ----------------------------------------------------------
//
// The box says how much waits; the panel is where the person sits down to plan:
// the waiting requests (renderNeeds — answering is unchanged), the open sprints
// and backlog from `bashy sprint agenda`, and a conversation with the steward.
// A conversation message decides nothing; only an answer to a request does.

// still: opened for a person who is looking elsewhere, as in the chat beside
// this page; nothing is scrolled.
function openPlan(e) {
  const panel = $("bd-plan");
  panel.hidden = false;
  if (state.data) renderTalk(state.data);
  loadAgenda();
  if (!e?.detail?.still) panel.scrollIntoView({ block: "nearest" });
}

async function loadAgenda() {
  const host = $("bd-plan-agenda");
  host.replaceChildren(el("p", "meta", "Reading the sprints and backlog…"));
  let r;
  try { r = await fetch(url("api/sprint/agenda")); } catch (e) { r = { ok: false, status: 0, json: async () => ({ error: String(e) }) }; }
  const body = await r.json().catch(() => ({}));
  if (!r.ok) {
    host.replaceChildren(el("p", "meta", "Sprints and backlog are not shown: " + (body.error || ("HTTP " + r.status)) +
      ". Or run: bashy sprint agenda"));
    return;
  }
  renderAgenda(body);
}

function renderAgenda(a) {
  const host = $("bd-plan-agenda");
  const list = (items) => {
    const ul = el("ul");
    for (const t of items) ul.append(el("li", null, t));
    return ul;
  };
  const counts = (m) => Object.entries(m || {}).map(([k, v]) => k + " " + v).join(" · ") || "none";
  const sprints = a.sprints || [];
  const b = a.backlog || {};
  const g = b.grooming || {};
  const dups = g.duplicates || [];
  const stale = g.stale || { count: 0, ids: [] };
  const ages = b.by_age || {};
  host.replaceChildren(
    el("h3", null, "Open sprints (" + sprints.length + ")"),
    sprints.length ? list(sprints.map((s) => "#" + s.number + " " + s.title + " · " + s.state +
      (s.blocked ? " · blocked" : "") + " · stories " + counts(s.stories))) : el("p", "meta", "No open sprint."),
    el("h3", null, "Backlog (" + (b.count || 0) + ")"),
    list(["by source: " + counts(b.by_source), "by priority: " + counts(b.by_priority),
      "by age: under 7d " + (ages.under_7d || 0) + " · 7–30d " + (ages["7d_to_30d"] || 0) + " · over 30d " + (ages.over_30d || 0)]),
    el("h3", null, "Duplicates (" + dups.length + ")"),
    dups.length ? list(dups.map((d) => d.title + " — " + (d.ids || []).join(", "))) : el("p", "meta", "None found."),
    el("h3", null, "Stale (" + (stale.count || 0) + ")"),
    stale.count ? list([(stale.ids || []).join(", ")]) : el("p", "meta", "None."),
  );
}

// renderTalk embeds the Meet 1:1 page for the steward seat when it is live
// (the board's steward panel: running and an agent), and otherwise says how to
// start planning. The frame is rebuilt only when the agent changes, so a
// refresh never reloads a conversation in progress.
function renderTalk(d) {
  const host = $("bd-plan-talk");
  const seat = window.bashyBoard.rows(d, "steward")[0] || {};
  const agent = String(seat.running) === "true" ? String(seat.agent || "") : "";
  if (host.dataset.agent === agent && host.childElementCount) return;
  host.dataset.agent = agent;
  if (agent) {
    const frame = el("iframe");
    frame.src = meetHref("dm", agent);
    frame.title = "Conversation with " + agent;
    host.replaceChildren(el("h3", null, "Talk it over with " + agent), frame,
      el("p", "meta", "A message here decides nothing; answer a request to decide it."));
    return;
  }
  const notice = el("p", "notice");
  notice.append(document.createTextNode("No steward is live to plan with. Two ways to plan: start the steward with "),
    el("code", null, "bashy steward start"),
    document.createTextNode(', or ask your assistant "plan my sprints with me".'));
  const parts = [el("h3", null, "Conversation"), notice];
  if (seat.agent) parts.push(conversationLink("dm", seat.agent, "Chat 1:1 with " + seat.agent));
  host.replaceChildren(...parts);
}

function init() {
  mountSections();
  document.addEventListener("bashy-plan", openPlan);
  $("bd-plan-close").addEventListener("click", () => { $("bd-plan").hidden = true; });
  const params = new URLSearchParams(location.hash.replace(/^#/, ""));
  function openDetail(query) {
    if (query.has("needs")) openPlan();
    if (query.has("quota")) document.querySelector("bashy-stats").open({detail:"quota"});
  }
  openDetail(params);
  window.addEventListener("hashchange", () => {
    openDetail(new URLSearchParams(location.hash.slice(1)));
    writeHash();
  });
  $("needs-btn")?.addEventListener("click", (e) => { e.preventDefault(); openPlan(); });
  state.all = params.get("all") === "1";
  state.runbook = params.get("runbook") || "";
  restoreFilter(params);
  writeHash();
  $("f-private").checked = showPrivate();
  $("f-private").addEventListener("change", () => {
    try { localStorage.setItem(SHOW_PRIVATE_STORE, $("f-private").checked ? "1" : "0"); } catch (_) {}
    // A fresh page: no private record may stay in memory or in the document.
    location.reload();
  });
  $("f-all").checked = state.all;
  $("f-all").addEventListener("change", () => {
    state.all = $("f-all").checked;
    writeHash();
    if (!syncTransport() && state.data) renderSprints(state.data);
  });
  $("f-refresh").addEventListener("click", () => { if (pollTimer) load(); else restartTransport(); });

  // The shell is already painted (static HTML); start the one stream.
  // The fallback poll starts only inside streamLoop, if it cannot open.
  streamLoop();
}

if ($("bd-sprints")?.hasAttribute("data-record")) {
  window.drawSprints = data => {
    if (data?.read_only !== true || data.op !== "sprint") return;
    const cards = el("div", "cards");
    for (const sp of data.sprints) cards.append(sprintEl(sp, sp.stories, true));
    if (!cards.childElementCount) cards.append(el("p", "empty", "No open sprints."));
    $("bd-sprints").replaceChildren(cards);
  };
} else {
  init();
}
