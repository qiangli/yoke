// page.js — the page-side core of bashy browser live.
//
// Every DOM read or write the extension performs on a page lives here,
// in one file, so that:
//   - background.js injects it once per frame (ISOLATED world, `files:`,
//     after guard.js — the sensitive-input field check it relies on) and
//     then calls globalThis.__bashyPage.<fn>(params);
//   - the Go fixture tests load the very same bytes into a headless
//     Chrome isolated world and exercise them against local fixture
//     pages (pkg/browser/live/page_test.go), so a behavior change is
//     tested, not string-matched.
//
// Functions return plain JSON-serializable objects. A failure is
// reported as { error: "..." } rather than thrown, so the caller can
// tell "the page said no" from "injection failed".
(() => {
  const VERSION = 20;
  if (globalThis.__bashyPage && globalThis.__bashyPage.version === VERSION) return;

  // Native controls plus the ARIA widgets component libraries build
  // forms from (Material/Fluent/Headless UI selects, comboboxes, radio
  // groups) and the <label> of a visually hidden radio/checkbox.
  // contenteditable is editable for "", "true" and "plaintext-only"; "false" is not.
  const EDITABLE_SEL = "[contenteditable=''], [contenteditable='true' i], [contenteditable='plaintext-only' i]";
  const CANDIDATES = "a, button, input, select, textarea, label, [role='button'], [role='link'], " +
    "[role='combobox'], [role='listbox'], [role='option'], [role='radio'], [role='checkbox'], " +
    "[role='switch'], [role='tab'], [role='menuitem'], [role='menuitemradio'], [aria-haspopup='listbox'], " +
    EDITABLE_SEL;
  const LANDMARKS = "nav, aside, [role='navigation'], [role='complementary']";
  // Indexes are ephemeral addresses. Keep the identity captured by the last
  // extract so a later insertion cannot redirect a write to another field.
  const extracted = new Map();

  function deepElements(root, selector) {
    const found = [];
    function walk(node) {
      for (const el of node.querySelectorAll("*")) {
        if (el.matches(selector)) found.push(el);
        if (el.shadowRoot) walk(el.shadowRoot);
        if (globalThis.__bashyCDPTraverseFrames && (el.localName === "iframe" || el.localName === "frame")) {
          try { if (el.contentDocument) walk(el.contentDocument); } catch (_) { /* cross-origin frame */ }
        }
      }
    }
    walk(root);
    return found;
  }

  function fieldLabel(el) {
    const labelled = (el.getAttribute("aria-labelledby") || "").split(/\s+/).filter(Boolean)
      .map((id) => el.getRootNode().getElementById && el.getRootNode().getElementById(id))
      .filter(Boolean).map((node) => node.textContent.trim()).join(" ");
    let labels = el.labels && Array.from(el.labels).map((node) => node.textContent.trim()).join(" ");
    if (!labels && el.id && !el.labels && el.getRootNode().querySelectorAll) {
      labels = Array.from(el.getRootNode().querySelectorAll("label[for]"))
        .filter((l) => l.getAttribute("for") === el.id).map((l) => l.textContent.trim()).join(" ");
    }
    return (el.getAttribute("aria-label") || labelled || labels ||
      (el.closest("label") && el.closest("label").textContent) ||
      el.getAttribute("placeholder") || el.getAttribute("title") || "").replace(/\s+/g, " ").trim();
  }

  // labelTarget: a label's control, including a contenteditable it points at
  // with for= (not a labelable element, so label.control is null).
  function labelTarget(label) {
    if (label.control) return label.control;
    const id = label.getAttribute("for");
    const t = id && label.getRootNode().getElementById && label.getRootNode().getElementById(id);
    return t && t.matches(EDITABLE_SEL) ? t : null;
  }

  function cssEscape(value) {
    return globalThis.CSS && CSS.escape ? CSS.escape(value) : String(value).replace(/[^a-zA-Z0-9_-]/g, (c) => "\\" + c.codePointAt(0).toString(16) + " ");
  }

  // A selector is stable across sibling insertions when the field has an id.
  // For unmarked controls, the structural path remains a useful explicit
  // address and identity checks protect index writes if that path shifts.
  function selectorOf(el) {
    const parts = [];
    let cur = el;
    while (cur && cur.nodeType === Node.ELEMENT_NODE) {
      const root = cur.getRootNode();
      let anchored = false;
      if (cur.id && root.querySelectorAll("#" + cssEscape(cur.id)).length === 1) {
        parts.unshift("#" + cssEscape(cur.id));
        anchored = true;
      } else if (cur.getAttribute("name") && root.querySelectorAll(`${cur.localName}[name=${JSON.stringify(cur.getAttribute("name"))}]`).length === 1) {
        parts.unshift(`${cur.localName}[name=${JSON.stringify(cur.getAttribute("name"))}]`);
        anchored = true;
      } else {
        const tag = cur.localName;
        const siblings = cur.parentNode && cur.parentNode.children ? Array.from(cur.parentNode.children).filter((x) => x.localName === tag) : [];
        parts.unshift(tag + (siblings.length > 1 ? `:nth-of-type(${siblings.indexOf(cur) + 1})` : ""));
      }
      if (anchored || !cur.parentElement) {
        if (root.nodeType === Node.DOCUMENT_FRAGMENT_NODE && root.host) {
          parts.unshift(">>>");
          cur = root.host;
          continue;
        }
        break;
      }
      cur = cur.parentElement;
    }
    const local = parts.join(" ").replace(/\s*>>>\s*/g, " >>> ");
    const frame = el.ownerDocument && el.ownerDocument.defaultView && el.ownerDocument.defaultView.frameElement;
    return frame && globalThis.__bashyCDPTraverseFrames ? `framecss:${selectorOf(frame)}::${local}` : local;
  }

  function identityOf(el) {
    const tag = el.localName;
    const name = el.getAttribute("name") || "";
    const label = fieldLabel(el);
    // HTML IDs are scoped to their document/root and need not be unique.
    // Keep familiar IDs only when they uniquely identify a top-document
    // element; qualify shadow, duplicate-ID and traversed-frame fields.
    const uniqueDocumentID = el.id && el.getRootNode() === document &&
      document.querySelectorAll("#" + cssEscape(el.id)).length === 1;
    const stable_id = uniqueDocumentID ? el.id : selectorOf(el);
    return { tag, name, label, stable_id };
  }

  function sameIdentity(a, b) {
    return a && b && a.tag === b.tag && a.name === b.name && a.label === b.label && a.stable_id === b.stable_id;
  }

  function resolveSelector(root, selector) {
    const s = String(selector || "").trim();
    if (s.startsWith("framecss:")) {
      const cut = s.lastIndexOf("::");
      if (cut < 0) return [];
      const frames = resolveSelector(root, s.slice(9, cut));
      return frames.flatMap((frame) => {
        try { return frame.contentDocument ? resolveSelector(frame.contentDocument, s.slice(cut + 2)) : []; }
        catch (_) { return []; }
      });
    }
    if (s.startsWith("text=") || s.startsWith("label=")) {
      const want = norm(s.slice(s.indexOf("=") + 1));
      const pool = deepElements(root, CANDIDATES);
      if (s.startsWith("label=")) {
        const matches = pool.filter((el) => norm(fieldLabel(el)).includes(want))
          .map((el) => el.tagName === "LABEL" ? labelTarget(el) : el).filter(Boolean);
        return [...new Set(matches)];
      }
      return [...new Set(pool.filter((el) => norm(labelOf(el) || el.textContent).includes(want))
        .map((el) => el.tagName === "LABEL" && labelTarget(el) ? labelTarget(el) : el))];
    }
    if (s.startsWith("xpath=") || s.startsWith("/") || s.startsWith("(")) {
      const expr = s.startsWith("xpath=") ? s.slice(6) : s;
      const found = [];
      function evaluate(node) {
        // Chrome rejects a ShadowRoot as an XPath context. Evaluate a
        // detached mirror and map its elements back to the open root.
        let context = node, doc = node.nodeType === Node.DOCUMENT_NODE ? node : (node.ownerDocument || document), original = null, mirrored = null;
        if (node.nodeType === Node.DOCUMENT_FRAGMENT_NODE && node.host) {
          doc = document.implementation.createHTMLDocument("");
          const clone = (from, to) => {
            for (const child of from.children) {
              const copy = child.cloneNode(false);
              to.appendChild(copy);
              original.push(child); mirrored.push(copy);
              clone(child, copy);
            }
          };
          original = []; mirrored = [];
          clone(node, doc.body);
          context = doc;
        }
        const result = doc.evaluate(expr, context, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null);
        for (let i = 0; i < result.snapshotLength; i++) {
          const el = result.snapshotItem(i);
          const mapped = mirrored ? original[mirrored.indexOf(el)] : el;
          if (mapped && mapped.nodeType === Node.ELEMENT_NODE) found.push(mapped);
        }
      }
      function walk(node) {
        evaluate(node);
        for (const el of node.querySelectorAll("*")) {
          if (el.shadowRoot) walk(el.shadowRoot);
          if (globalThis.__bashyCDPTraverseFrames && (el.localName === "iframe" || el.localName === "frame")) {
            try { if (el.contentDocument) walk(el.contentDocument); } catch (_) { /* cross-origin frame */ }
          }
        }
      }
      walk(root);
      return [...new Set(found)];
    }
    // Explicit shadow boundary syntax. An ordinary CSS selector searches
    // every open root, so callers need not know whether a widget is shadowed.
    const stages = s.split(/\s*>>>\s*/);
    let roots = [root];
    for (let i = 0; i < stages.length; i++) {
      const matches = roots.flatMap((r) => i ? Array.from(r.querySelectorAll(stages[i])) : deepElements(r, stages[i]));
      if (i === stages.length - 1) return matches;
      roots = matches.map((el) => el.shadowRoot).filter(Boolean);
    }
    return [];
  }

  function shown(el) {
    const cs = el.ownerDocument.defaultView.getComputedStyle(el);
    if (cs.visibility === "hidden" || cs.display === "none" || cs.opacity === "0") return false;
    const r = el.getBoundingClientRect();
    return r.width > 0 && r.height > 0;
  }

  function boxOf(el) {
    const r = el.getBoundingClientRect();
    return { x: Math.round(r.x), y: Math.round(r.y), w: Math.round(r.width), h: Math.round(r.height) };
  }

  // labelOf is the accessible-ish name: visible text, then value,
  // aria-label, title, and an inline <svg><title> — so icon-only
  // buttons (a dialog's X) are listed and addressable by name.
  function labelOf(el) {
    let s = (el.innerText || "").trim() || (el.value || "").trim() ||
      (el.getAttribute("aria-label") || "").trim() || (el.getAttribute("title") || "").trim();
    if (!s) {
      const t = el.querySelector && el.querySelector("svg title, [aria-label], [title], img[alt]");
      if (t) s = (t.textContent || t.getAttribute("aria-label") || t.getAttribute("title") || t.getAttribute("alt") || "").trim();
    }
    return s.replace(/\s+/g, " ");
  }

  // nameOf is labelOf without the field's value, for guarded fields.
  function nameOf(el) {
    return ((el.getAttribute("aria-label") || "").trim() || (el.getAttribute("title") || "").trim() ||
      (el.getAttribute("placeholder") || "").trim()).replace(/\s+/g, " ");
  }

  function scopeRoot(params) {
    if (!params.scope) return document;
    try { return resolveSelector(document, params.scope)[0] || null; }
    catch (_) { return null; }
  }

  // candidate drops elements that would only duplicate another entry:
  // a <label> counts only when it stands in for a hidden radio/checkbox
  // (the visible control of a styled group), and an element nested in
  // another candidate widget (a span[role=option] inside a button) is
  // skipped unless it is an option/radio of its own.
  function candidate(el) {
    if (el.tagName === "LABEL") {
      const c = el.control;
      return !!c && (c.type === "radio" || c.type === "checkbox") && !shown(c);
    }
    return true;
  }

  // valueOf is the widget's CURRENT value as a user sees it.
  function valueOf(el) {
    const tag = el.tagName;
    const role = el.getAttribute("role") || "";
    if (tag === "SELECT") {
      const o = el.selectedOptions && el.selectedOptions[0];
      return o ? o.text.trim() : "";
    }
    if (tag === "INPUT" && (el.type === "radio" || el.type === "checkbox")) return el.checked ? "checked" : "unchecked";
    if (tag === "LABEL" && el.control) return el.control.checked ? "checked" : "unchecked";
    const ac = el.getAttribute("aria-checked") || el.getAttribute("aria-selected");
    if (ac) return ac === "true" ? "checked" : "unchecked";
    if (role === "combobox" || el.getAttribute("aria-haspopup")) {
      if ("value" in el && tag === "INPUT") return el.value;
      return (el.getAttribute("aria-valuetext") || el.innerText || "").trim();
    }
    return null;
  }

  // candidates is THE enumeration: extract numbers it, and click/type
  // --index resolve through it, so [N] in a listing is the element an
  // index-addressed action hits.
  function candidates(params) {
    const root = scopeRoot(params) || document;
    const navFilter = !params.scope;
    const includeHidden = !!params.include_hidden;
    const out = [];
    for (const el of deepElements(root, CANDIDATES)) {
      if (!candidate(el)) continue;
      if (navFilter && el.closest && el.closest(LANDMARKS)) continue;
      if (!includeHidden && !shown(el)) continue;
      out.push(el);
    }
    return out;
  }

  function extract(params) {
    params = params || {};
    const SCOPE_SEL = (params.scope || "").trim();
    const MATCH = (params.match_text || params.goal || "").trim();
    const LIMIT = params.limit && params.limit > 0 ? params.limit : 50;
    const OFFSET = params.offset && params.offset > 0 ? params.offset : 0;
    const root = SCOPE_SEL ? scopeRoot(params) : document;
    if (!root) {
      return { title: document.title, url: location.href, content: "", elements: "", error: "extract: scope " + SCOPE_SEL + " not found" };
    }
    const want = MATCH.toLowerCase();
    const matches = [];
    const indexOf = new Map();
    const all = candidates(params);
    extracted.set(JSON.stringify([params.scope || "", !!params.include_hidden]), all.map(identityOf));
    for (let i = 0; i < all.length; i++) {
      const el = all[i];
      if (want) {
        const ph = el.getAttribute("placeholder") || "";
        const ar = el.getAttribute("aria-label") || "";
        if (labelOf(el).toLowerCase().indexOf(want) < 0 &&
            ph.toLowerCase().indexOf(want) < 0 &&
            ar.toLowerCase().indexOf(want) < 0) continue;
      }
      matches.push(el);
      indexOf.set(el, i + 1);
    }
    const total = matches.length;
    const slice = matches.slice(OFFSET, OFFSET + LIMIT);
    const lines = [];
    const records = [];
    for (let j = 0; j < slice.length; j++) {
      const el = slice[j];
      const tag = el.tagName.toLowerCase();
      // A password input never shows its value in a listing; other
      // fields are read as-is.
      const g = guardOf(el);
      const pw = isPasswordInput(el);
      const text = (pw ? nameOf(el) : labelOf(el)).slice(0, 80);
      const attrs = {};
      const attrPairs = [];
      for (const a of ["type", "placeholder", "href", "name", "value", "role", "aria-label"]) {
        const v = el.getAttribute(a);
        if (v && !(pw && a === "value")) {
          attrs[a] = String(v).slice(0, 60);
          attrPairs.push(`${a}="${String(v).slice(0, 60)}"`);
        }
      }
      if (g.guarded) {
        attrs.guarded = g.reason;
        attrPairs.push(`guarded="${g.reason}"`);
      }
      const val = pw ? null : valueOf(el);
      if (val !== null) {
        attrs.current = String(val).slice(0, 60);
        attrPairs.push(`current="${attrs.current}"`);
      }
      if (el.tagName === "SELECT") {
        const opts = Array.from(el.options).slice(0, 12).map((o) => o.text.trim());
        attrs.options = opts.join(" | ");
        attrPairs.push(`options="${attrs.options}${el.options.length > 12 ? " | ..." : ""}"`);
      }
      const vis = shown(el);
      // The index is the CLICK ADDRESS in the full enumeration, so a
      // filtered (--match) listing still prints indexes that click
      // --index resolves to the same element.
      const idx = want ? indexOf.get(el) : OFFSET + j + 1;
      const identity = identityOf(el);
      const selector = selectorOf(el);
      lines.push(`[${idx}]${vis ? "" : " (hidden)"} ${selector} <${tag} ${attrPairs.join(" ")}>${text}</${tag}>`);
      const line = `<${tag} ${attrPairs.join(" ")}>${text}</${tag}>`;
      records.push({ index: idx, tag: tag, text: text, attrs: attrs, visible: vis, box: boxOf(el), line: line,
        stable_id: identity.stable_id, label: identity.label, selector: selector, name: identity.name });
    }
    const shownRoot = root === document ? document.body : root;
    const body = shownRoot ? visibleTextOf(shownRoot) : "";
    const viewport = {
      width: Math.round(document.documentElement.clientWidth || window.innerWidth || 0),
      height: Math.round(document.documentElement.clientHeight || window.innerHeight || 0),
      dpr: window.devicePixelRatio || 1,
    };
    return {
      title: document.title,
      url: location.href,
      content: body.length > 16000 ? body.slice(0, 16000) + "\n... (truncated)" : body,
      elements: lines.join("\n"),
      total: total,
      count: all.length,
      truncated: total > (OFFSET + LIMIT),
      viewport: viewport,
      data: JSON.stringify({ viewport: viewport, elements: records }),
    };
  }

  // opts.visibleOnly refuses a selector that matches only hidden
  // elements. Explicit --include-hidden still permits hidden controls.
  function resolveTarget(params, opts) {
    if (params.element_id && params.element_id > 0) {
      const flat = candidates(params);
      const el = flat[params.element_id - 1];
      if (!el) return { __miss: `element index ${params.element_id} out of range (extract listed ${flat.length})`, __notfound: true };
      if (opts && opts.write) {
        const identities = extracted.get(JSON.stringify([params.scope || "", !!params.include_hidden]));
        const expected = params.expected_identity || (identities && identities[params.element_id - 1]);
        if (!sameIdentity(expected, identityOf(el))) return {
          __miss: `guard:fill-mismatch: index ${params.element_id} no longer identifies the extracted field`,
          __mismatch: true,
        };
      }
      return el;
    }
    if (params.selector) {
      const scoped = scopeRoot(params);
      let matches;
      try { matches = resolveSelector(scoped || document, params.selector); }
      catch (e) {
        const numeric = /^[0-9]+$/.test(params.selector);
        return {
          __miss: numeric
            ? `${JSON.stringify(params.selector)} is not a CSS selector; pass an element index as element_id (bashy browser click --index ${params.selector})`
            : `${JSON.stringify(params.selector)} is not a valid selector: ${String((e && e.message) || e)}`,
        };
      }
      const el = matches[0];
      if (!el) return { __miss: `no element matches selector ${JSON.stringify(params.selector)}`, __notfound: true };
      // Prefer the first VISIBLE match: a selector like input[type=text]
      // also matches inputs in collapsed/display:none steps.
      if (!params.include_hidden && !shown(el)) {
        const vis = matches.find(shown);
        if (vis) return vis;
        if (opts && opts.visibleOnly) {
          return { __miss: `selector ${JSON.stringify(params.selector)} matches only hidden elements (pass --include-hidden to act on one anyway)`, __notfound: true };
        }
      }
      return el;
    }
    if (params.match_text) return byText(params);
    return { __miss: "no selector, element index, or match text given" };
  }

  function norm(s) {
    return String(s || "").replace(/\s+/g, " ").trim().toLowerCase();
  }

  function topmostDialog() {
    const open = Array.from(document.querySelectorAll(
      "dialog[open], [role='dialog'], [role='alertdialog'], [aria-modal='true']")).filter(shown);
    return open.length ? open[open.length - 1] : null;
  }

  // reachable: the element's centre is not covered by something else
  // (an overlay, a sticky header).
  function reachable(el) {
    const r = el.getBoundingClientRect();
    const x = r.x + r.width / 2, y = r.y + r.height / 2;
    if (x < 0 || y < 0 || x > innerWidth || y > innerHeight) return true; // off-screen: click scrolls it in
    const hit = document.elementFromPoint(x, y);
    return !hit || hit === el || el.contains(hit) || hit.contains(el);
  }

  // byText resolves click/type --text by RANK, not document order:
  // exact name > prefix > substring; inside the open dialog > elsewhere;
  // buttons/fields > links; main content > nav/aside/header/footer;
  // uncovered > covered. A tie on the best rank is refused with the
  // candidates, so the caller picks with --index instead of hitting a
  // neighbour.
  function byText(params) {
    const want = norm(params.match_text);
    const root = scopeRoot(params) || document;
    const dialog = params.scope ? null : topmostDialog();
    const all = candidates(Object.assign({}, params, { scope: params.scope || "", include_hidden: false }));
    const indexOf = new Map(all.map((el, i) => [el, i + 1]));
    const pool = deepElements(root, CANDIDATES).filter((el) => shown(el));
    const scored = [];
    for (const el of pool) {
      const names = [labelOf(el), el.getAttribute("aria-label"), el.getAttribute("title"), el.getAttribute("placeholder")].map(norm);
      let m = 0;
      for (const n of names) {
        if (!n) continue;
        if (n === want) m = Math.max(m, 3);
        else if (n.startsWith(want)) m = Math.max(m, 2);
        else if (n.indexOf(want) >= 0) m = Math.max(m, 1);
      }
      if (!m) continue;
      const tag = el.tagName.toLowerCase();
      const role = el.getAttribute("role") || "";
      const isLink = tag === "a" || role === "link";
      const inDialog = dialog ? (dialog.contains(el) ? 1 : 0) : 0;
      const inChrome = el.closest("nav, aside, header, footer, [role='navigation'], [role='complementary'], [role='banner'], [role='contentinfo']") ? 0 : 1;
      const key = [inDialog, m, isLink ? 0 : 1, inChrome, reachable(el) ? 1 : 0];
      scored.push({ el, key });
    }
    if (!scored.length) return { __miss: `no element whose text contains ${JSON.stringify(params.match_text)}`, __notfound: true };
    const cmp = (a, b) => { for (let i = 0; i < a.key.length; i++) if (a.key[i] !== b.key[i]) return b.key[i] - a.key[i]; return 0; };
    scored.sort(cmp);
    const ties = scored.filter((s) => cmp(s, scored[0]) === 0);
    if (ties.length > 1) {
      const list = ties.slice(0, 6).map((s) => `[${indexOf.get(s.el) || "?"}] ${describe(s.el)}`).join("; ");
      return { __miss: `${ties.length} elements match ${JSON.stringify(params.match_text)} equally (${list}); use --index N or a --scope` };
    }
    return scored[0].el;
  }

  // miss reports an unresolved target; notfound tells background.js to
  // try the next frame rather than fail.
  function miss(verb, el) {
    return { error: `${verb}: ${el.__miss}`, notfound: !!el.__notfound };
  }

  // count is this frame's enumeration size, so background.js can map a
  // tab-wide index onto (frame, local index) exactly as extract numbers.
  function count(params) {
    params = params || {};
    if (params.scope && !scopeRoot(params)) return { count: 0 };
    return { count: candidates(params).length };
  }

  function describe(el) {
    const tag = el.tagName ? el.tagName.toLowerCase() : "?";
    // labelOf reads a field's value; a guarded field is described by its
    // name only, so no message echoes what is in it.
    const label = (guardOf(el).guarded ? nameOf(el) : labelOf(el)).slice(0, 60);
    return label ? `<${tag}> ${label}` : `<${tag}>`;
  }

  function focusable(el) {
    return el.matches && el.matches("input, textarea, select, " + EDITABLE_SEL + ", [tabindex]");
  }

  // CLICK_OBSERVE_MS bounds the post-click watch. A click's effect is
  // almost always synchronous (handler runs on dispatch); a short watch
  // also catches the first paint of a same-tick re-render, while a long
  // one would report whatever the page did next on its own. Polled in
  // slices so a navigation — which unloads this world mid-watch — is
  // reported as soon as the URL moves instead of at the bound.
  const CLICK_OBSERVE_MS = 350;
  // A client-side route often changes the URL only after its data came, so
  // a click that showed nothing yet is watched longer, for the URL and a
  // dialog alone: those are not things a page does on its own.
  const CLICK_ROUTE_MS = 1000;

  // openRoots lists root and every open shadow root below it: a mutation
  // observer stops at a shadow boundary.
  function openRoots(root) {
    const out = [root];
    for (const el of root.querySelectorAll("*")) if (el.shadowRoot) out.push(...openRoots(el.shadowRoot));
    return out;
  }

  // controlState is the live state of the controls a click on el sets by
  // itself: el, the control its label names, and the radio group either is in.
  // A toggled checkbox is a property, which no mutation observer sees. Other
  // controls are left out: a value there may have changed on its own. The
  // values are only compared here; none is returned.
  function controlState(el) {
    const label = el.closest("label");
    const c = el.matches("input, textarea, select") ? el : label && labelTarget(label);
    if (!c) return "";
    const group = c.type === "radio" && c.name
      ? Array.from(c.getRootNode().querySelectorAll("input[type='radio']")).filter((r) => r.name === c.name && r.form === c.form)
      : [c];
    return group.map((r) => `${!!r.checked} ${!!r.indeterminate} ${r.value}`).join("\n");
  }

  // routes: can a click on el lead to another page or view? Not on a field
  // or a checkbox, which would only be held up by the longer watch.
  function routes(el) {
    if (el.isContentEditable || /^(TEXTAREA|SELECT|LABEL)$/.test(el.tagName)) return false;
    return el.tagName !== "INPUT" || /^(submit|button|image)$/.test(el.type);
  }

  // click reports the OBSERVED effect, not the dispatch: navigated (the
  // URL moved), dialog (a DOM dialog opened), dom-changed (the observer
  // saw a mutation after the click, whoever made it, or the clicked control's
  // state changed and stayed changed), or no-effect (nothing observable within the bound).
  // A click that resolved nothing is still an error, never a success.
  async function click(params) {
    const el = resolveTarget(params, { visibleOnly: true, write: true });
    if (el && el.__miss) return miss("click", el);
    const matched = describe(el);
    const beforeURL = location.href;
    const hadDialog = !!topmostDialog();
    const roots = openRoots(document);
    let changed = false;
    let observer = null;
    try {
      observer = new MutationObserver(() => { changed = true; });
      for (const r of roots) observer.observe(r, { childList: true, attributes: true, characterData: true, subtree: true });
    } catch (_) { observer = null; }
    try { el.scrollIntoView({ block: "center", inline: "nearest" }); } catch (_) { /* detached */ }
    // HTMLElement.click() never moves focus; a real click on a field
    // does. Without this a following `type --selector input:focus`
    // (or a keyboard_press) lands on the previous element.
    if (focusable(el) && el.focus) el.focus();
    const before = controlState(el);
    el.click();
    let effect = "no-effect";
    const slice = 70;
    const bound = routes(el) ? CLICK_ROUTE_MS : CLICK_OBSERVE_MS;
    for (let waited = 0; waited < bound; waited += slice) {
      await wait(slice);
      try {
        if (location.href !== beforeURL) { effect = "navigated"; break; }
      } catch (_) { effect = "navigated"; break; } // the world went away with the page
      if (!hadDialog && topmostDialog()) { effect = "dialog"; break; }
      if (waited >= CLICK_OBSERVE_MS) continue;
      if (changed) { effect = "dom-changed"; break; }
      // Read at the end of the watch: a control the page snaps back to its
      // old state did not change.
      if (waited + slice >= CLICK_OBSERVE_MS) {
        if (el.isConnected && controlState(el) !== before) { effect = "dom-changed"; break; }
        if (observer) observer.disconnect();
      }
    }
    try { if (observer) observer.disconnect(); } catch (_) { /* unloaded */ }
    return { content: `clicked: ${effect}`, data: JSON.stringify({ matched, effect }) };
  }

  function currentValue(el) {
    if ("value" in el && !el.isContentEditable) return String(el.value);
    return (el.innerText || el.textContent || "").replace(/\n$/, "");
  }

  // fit: how far does the field, reading got, hold the text want? "yes",
  // "no", or "lost": all of it but blank lines at the start or end. An input or
  // textarea holds it exactly (its value has \n for every line end). A rich
  // editor's text is what it RENDERS: each line is a block, and block edges
  // and paragraph margins read as extra newlines — a blank line between two
  // paragraphs (\n\n) reads as 2 to 5 of them. So there every line must be the
  // same text in the same order, and every break of n newlines must read as at
  // least n (none lost) and at most 3n-1 (n-1 blank paragraphs with margins;
  // more means blank lines were added). Editors also write a space as U+00A0,
  // and where the element's CSS collapses white space a run reads as one.
  function fit(el, got, want) {
    const lf = (s) => String(s).replace(/\r\n?/g, "\n");
    got = lf(got);
    want = lf(want);
    if (!el.isContentEditable) return got === want ? "yes" : "no";
    const collapses = !keepsBreaks(el, /pre(?!-line)|break-spaces/);
    const parts = (s) => s.replace(collapses ? /[ \u00a0]+/g : /\u00a0/g, " ").replace(/^\n+|\n+$/g, "").split(/(\n+)/);
    const g = parts(got), w = parts(want);
    if (g.length !== w.length || !w.every((part, i) => i % 2 === 0
      ? g[i] === part
      : g[i].length >= part.length && g[i].length <= 3 * part.length - 1)) return "no";
    const wants = edgesOf(want);
    if (!wants.start && !wants.end) return "yes";
    const shows = edgeBreaks(el);
    if (shows.start >= wants.start && shows.end >= wants.end) return "yes";
    return want.trim() || shows.start ? "lost" : "no";
  }

  function keepsBreaks(el, how) {
    return how.test(el.ownerDocument.defaultView.getComputedStyle(el).whiteSpace);
  }

  // edgesOf counts the newlines before the first and after the last other
  // character; a text of newlines only has them all at the start.
  function edgesOf(s) {
    const start = /^\n*/.exec(s)[0].length;
    return { start, end: start === s.length ? 0 : /\n*$/.exec(s)[0].length };
  }

  // edgeBreaks is edgesOf for a rich editor. The rendered text cannot answer
  // it: three newlines at the end are one blank <p>, or three of plain text.
  // So count the line breaks in the DOM: a <br>, or a \n where the CSS keeps it.
  // The <br> that only ends a line with something on it is not a blank line.
  function edgeBreaks(el) {
    const blockOf = (n) => {
      let b = n.parentElement;
      while (b && b !== el && /^inline|^contents/.test(getComputedStyle(b).display)) b = b.parentElement;
      return b;
    };
    const marks = []; // {brk, br, block}
    const walker = el.ownerDocument.createTreeWalker(el, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
    for (let n = walker.nextNode(); n; n = walker.nextNode()) {
      if (n.nodeType === 1) {
        if (n.tagName === "BR") marks.push({ brk: true, br: true, block: blockOf(n) });
        continue;
      }
      const keeps = n.parentElement && keepsBreaks(n.parentElement, /pre|break-spaces/);
      const block = blockOf(n);
      const seen = n.data.replace(/[\u200b\ufeff]/g, "");
      for (const c of keeps ? seen : seen.replace(/[ \t\r\n]+/g, "")) marks.push({ brk: c === "\n", br: false, block });
    }
    const first = marks.findIndex((m) => !m.brk);
    if (first < 0) return { start: Math.max(0, marks.some((m) => m.br) ? marks.length - 1 : marks.length), end: 0 };
    let last = marks.length - 1;
    while (marks[last].brk) last--;
    let end = marks.length - 1 - last;
    const z = marks[marks.length - 1];
    if (end && z.br && marks[marks.length - 2].block === z.block) end--;
    return { start: first, end };
  }

  // liveField is the field a type addressed, now: the page may have put a
  // new element in its place while it handled the input. Only one that reads
  // as the same field is taken; anything else would be another field.
  function liveField(t) {
    if (t.el.isConnected) return t.el;
    const next = resolveTarget(t.params, { visibleOnly: true, write: true });
    if (!next || next.__miss || !sameIdentity(t.identity, identityOf(next))) {
      return { __miss: `the page replaced or removed ${t.matched} after the input, and it could not be found again; what it holds now is unknown` };
    }
    if (t.agent) {
      const g = guardOf(next);
      if (g.guarded || g.error) return { __miss: `the page replaced ${t.matched} after the input by a field under the sensitive-input guard (${g.reason || g.error})` };
    }
    if (retyped.has(t.el)) retyped.add(next);
    return (t.el = next);
  }

  // readField is what the addressed field holds now, against the text.
  function readField(t) {
    const el = liveField(t);
    if (el.__miss) return { fit: "gone", error: `type: ${el.__miss}` };
    const got = currentValue(el);
    return { fit: fit(el, got, t.text), got };
  }

  // hasFocus: would input go into el now? The focus is on it, inside it
  // (through shadow roots), or on the editor el is a part of.
  function hasFocus(el) {
    const within = (n, top) => {
      for (; n; n = n.parentNode || n.host) if (n === top) return true;
      return false;
    };
    let a = el.ownerDocument.activeElement;
    while (a && a.shadowRoot && a.shadowRoot.activeElement) a = a.shadowRoot.activeElement;
    return within(a, el) || (el.isContentEditable && !!a && a.isContentEditable && within(el, a));
  }

  // retyped holds the rich editors whose last text was sent twice. An editor
  // can take an input into its model and show it only later, so a field that
  // reads right after the second may still end up with both: every reply says
  // so, and the guard's verdict is no match.
  const retyped = new WeakSet();

  // standsTwice: does the field show the text more than once? Only asked when
  // it shows something other than the text and what it held before.
  function standsTwice(t, r) {
    const flat = (s) => s.replace(/[\s\u00a0]+/g, "");
    const want = flat(t.text);
    return !!want && r.fit === "no" && r.got !== t.before && flat(r.got).split(want).length > 2;
  }

  // notStuck is the error of a type whose field does not hold the text.
  function notStuck(t, r, note) {
    const at = describe(t.el), shows = `field shows ${JSON.stringify(r.got)}`;
    if (!retyped.has(t.el)) return `type: value did not stick on ${at}${note || ""}: wanted ${JSON.stringify(t.text)}, ${shows}`;
    if (standsTwice(t, r)) return `type: the text stands twice in ${at}: it showed nothing for 1 s, was typed a second time, and then took both; ${shows}`;
    return `type: value did not stick on ${at} after two attempts, and either may still show up, so check for doubled text: wanted ${JSON.stringify(t.text)}, ${shows}`;
  }

  // typedReply: what a finished type says, with what the field shows.
  function typedReply(t, r, how) {
    const matched = describe(t.el);
    const data = { matched, value: r.got, how };
    let content = "typed";
    if (retyped.has(t.el)) {
      data.attempts = 2;
      content = "typed on a second attempt: the first showed nothing for 1 s, so check for doubled text";
    }
    if (r.fit !== "lost") return { content, data: JSON.stringify(data) };
    const shows = edgeBreaks(t.el), wants = edgesOf(t.text.replace(/\r\n?/g, "\n"));
    const lost = ["start", "end"].filter((e) => shows[e] < wants[e])
      .map((e) => `${wants[e] - shows[e]} of ${wants[e]} blank line(s) at the ${e}`).join(" and ");
    data.lost = lost;
    return { content: `${content}${data.attempts ? "; the" : ", but the"} field does not show ${lost}`, data: JSON.stringify(data) };
  }

  // setNative assigns through the prototype's setter. Frameworks that
  // shadow `value` on the instance (React's tracker, Lit, Angular's
  // value accessor) then see the input event as a real change.
  function setNative(el, text) {
    const view = el.ownerDocument.defaultView;
    const proto = el instanceof view.HTMLTextAreaElement ? view.HTMLTextAreaElement.prototype
      : el instanceof view.HTMLSelectElement ? view.HTMLSelectElement.prototype
      : view.HTMLInputElement.prototype;
    const desc = Object.getOwnPropertyDescriptor(proto, "value");
    if (desc && desc.set) desc.set.call(el, text);
    else el.value = text;
  }

  function insertViaEditing(el, text) {
    // execCommand goes through the browser's editing pipeline: it
    // fires beforeinput/input exactly as typing does, which every
    // framework handles. Returns false where unsupported.
    try {
      if (el.isContentEditable) {
        const sel = getSelection();
        const r = document.createRange();
        r.selectNodeContents(el);
        sel.removeAllRanges();
        sel.addRange(r);
      } else if (el.select) {
        el.select();
      }
      if (text === "") return document.execCommand("delete", false);
      return document.execCommand("insertText", false, text);
    } catch (_) {
      return false;
    }
  }

  function wait(ms) {
    return new Promise((res) => setTimeout(res, ms));
  }

  // type fills the field and VERIFIES it: a framework that rejects or
  // resets the value is reported as an error naming what the field
  // shows, never as "typed".
  async function type(params) {
    const el = resolveTarget(params, { visibleOnly: true, write: true });
    if (el && el.__miss) return miss("type", el);
    // The sensitive-input guard, enforced here too: a client that skipped
    // bashy's gate still cannot fill a guarded field. The refusal never
    // echoes the text.
    const g = guardOf(el);
    if (g.guarded || g.error) {
      return { error: `type: refused by the sensitive-input guard (${g.reason || g.error}) on ${describe(el)}; a human must type this field (bashy browser routes it to the operator)`, guarded: true, reason: g.reason || "" };
    }
    return doneTyping(await typeInto(el, params, true));
  }

  // guardFill types an OPERATOR's answer the Go guard admitted for this
  // field (the hub checks the admission before this runs), past the field
  // check that stops an agent's own text, and VERIFIES it here, where the
  // value already is. Nothing it returns carries the value — not the
  // result, not an error, not a hash: only match/mismatch and two lengths.
  async function guardFill(params) {
    const el = resolveTarget(params, { visibleOnly: true, write: true });
    if (el && el.__miss) return miss("guard_fill", el);
    const r = await typeInto(el, params);
    const now = typing.el;
    doneTyping(r);
    if (r.error) return { error: `guard_fill: the answer did not stick on ${nameOf(el) || el.tagName.toLowerCase()}`, retry_trusted: !!r.retry_trusted };
    return Object.assign({ content: "filled" }, fillVerdict(now, params.text || ""));
  }

  // guardVerify compares the addressed field with the operator's answer
  // after a fill (background.js runs it once the synthetic and, if needed,
  // trusted insert are done): the verdict and the lengths, never the value.
  function guardVerify(params) {
    const el = resolveTarget(params, { visibleOnly: true, write: true });
    if (el && el.__miss) return miss("guard_fill", el);
    return fillVerdict(el, params.text || "");
  }

  function fillVerdict(el, text) {
    const got = currentValue(el);
    return { verified: fit(el, got, text) === "yes" && !retyped.has(el) ? "match" : "mismatch", field_len: got.length, value_len: text.length };
  }

  // TYPE_WAIT_MS: how long a field may take to show the input. Past it, a
  // field that still holds exactly what it held before has ignored the input,
  // and only then may the text be typed again: a field that shows anything
  // else took it, and a second time could double it.
  const TYPE_WAIT_MS = 1000;
  let typing = null; // the type in progress, for its trusted retry

  // doneTyping forgets the text, which may be an operator's answer: at once, or
  // when the trusted retry has had its time.
  function doneTyping(r) {
    const t = typing;
    if (!r.retry_trusted) typing = null;
    else setTimeout(() => { if (typing === t) typing = null; }, 15000);
    return r;
  }

  // overLimit: the error for a text longer than the field's maxlength. The
  // browser cuts typed text there, but a value set by script gets past it.
  function overLimit(el, text) {
    if (!/^(textarea|text|search|url|tel|email|password)$/.test(el.type) || !(el.maxLength >= 0)) return "";
    const n = text.replace(/\r\n?/g, "\n").length;
    return n > el.maxLength ? `type: ${describe(el)} has maxlength ${el.maxLength}, the text has ${n} characters; it was not set` : "";
  }

  // typeInto fills el. A rich editor gets at most two attempts: with
  // params.trusted the caller makes the second one, by trusted input.
  async function typeInto(el, params, agent) {
    const text = params.text || "";
    retyped.delete(el);
    const t = typing = { el, params, agent, text, before: currentValue(el), identity: identityOf(el), matched: describe(el) };
    const over = overLimit(el, text);
    if (over) return { error: over };
    try { el.scrollIntoView({ block: "center", inline: "nearest" }); } catch (_) { /* detached */ }
    if (el.focus) el.focus();
    const settle = params.settle_ms > 0 ? params.settle_ms : 80;
    const watch = async () => {
      for (const start = Date.now(); ;) {
        const r = readField(t);
        // After a second attempt the first may still show up: watch it all.
        if (retyped.has(t.el) ? standsTwice(t, r) : r.fit === "yes") return r;
        if (Date.now() - start >= TYPE_WAIT_MS) return r;
        await wait(10);
      }
    };
    let how = "editing";
    // The editing command types where the focus is: not when that is elsewhere.
    const sent = (el.isContentEditable || hasFocus(el)) && insertViaEditing(el, text);
    let r = sent ? await watch() : readField(t);
    if (r.fit === "no" && r.got === t.before && !(params.trusted && t.el.isContentEditable)) {
      const tooLong = overLimit(t.el, text);
      if (tooLong) return { error: tooLong };
      how = "setter";
      if (sent && t.el.isContentEditable) retyped.add(t.el);
      if ("value" in t.el && !t.el.isContentEditable) {
        setNative(t.el, text);
      } else {
        t.el.textContent = text;
      }
      t.el.dispatchEvent(new InputEvent("input", { bubbles: true, composed: true, inputType: "insertText", data: text }));
      r = await watch();
    }
    t.el.dispatchEvent(new Event("change", { bubbles: true }));
    // Let the framework re-render; a controlled field that rejected
    // the value snaps back here.
    await wait(settle);
    r = r.fit === "yes" && !retyped.has(t.el) ? await watch() : readField(t);
    if (r.fit === "gone") return { error: r.error };
    if (r.fit === "no") {
      return {
        error: notStuck(t, r),
        retry_trusted: r.got === t.before && !retyped.has(t.el),
        data: JSON.stringify({ matched: describe(t.el), wanted: text, got: r.got, how: how }),
      };
    }
    return typedReply(t, r, how);
  }

  // focusTarget readies the field of the type in progress for the trusted
  // retry: focused, its contents selected, so Input.insertText replaces them.
  // The page had time since the first attempt, so it looks again: a field that
  // holds the text by now is done, one that shows anything new is left alone.
  function focusTarget() {
    const t = typing;
    if (!t) return { error: "type: the page was loaded again before the trusted retry" };
    const r = readField(t);
    if (r.fit === "gone") return { error: r.error };
    if (r.fit !== "no") return typedReply(t, r, "late");
    const el = t.el;
    if (r.got !== t.before) return { error: notStuck(t, r) };
    if (el.focus) el.focus();
    if (!hasFocus(el)) return { error: focusMoved(el) };
    try {
      if (el.isContentEditable) {
        const range = document.createRange();
        range.selectNodeContents(el);
        getSelection().removeAllRanges();
        getSelection().addRange(range);
      } else if (el.select) {
        el.select();
      }
    } catch (_) { /* not selectable */ }
    if (el.isContentEditable) retyped.add(el);
    return { ok: true, matched: describe(el) };
  }

  function focusMoved(el) {
    const a = deepActive();
    return `type: the focus moved from ${describe(el)} to ${a && a !== document.body ? describe(a) : "nothing"}, so trusted input would not reach the field`;
  }

  // readTyped verifies the trusted retry on the field the type addressed,
  // wherever the focus is by now. done: a later look cannot change the answer;
  // a rich editor may still show the first attempt, until params.last.
  function readTyped(params) {
    const t = typing;
    if (!t) return { done: true, error: "type: the page was loaded again after the trusted retry; what the field holds is unknown" };
    const r = readField(t);
    if (r.fit === "gone") return { error: r.error };
    const done = retyped.has(t.el) ? standsTwice(t, r) : r.fit === "yes";
    if (done || (params && params.last)) typing = null;
    if (r.fit !== "no") return Object.assign({ done }, typedReply(t, r, "trusted"));
    const moved = hasFocus(t.el) ? "" : `; ${focusMoved(t.el).slice("type: ".length)}`;
    return { done, error: notStuck(t, r, " (synthetic and trusted input)") + moved };
  }

  // realClick fires the pointer/mouse sequence a user produces;
  // many listboxes open on mousedown/pointerdown, not on click.
  function realClick(el) {
    try { el.scrollIntoView({ block: "center", inline: "nearest" }); } catch (_) { /* detached */ }
    const r = el.getBoundingClientRect();
    const o = { bubbles: true, cancelable: true, composed: true, view: window, button: 0,
      clientX: r.x + r.width / 2, clientY: r.y + r.height / 2 };
    el.dispatchEvent(new PointerEvent("pointerdown", Object.assign({ pointerType: "mouse", isPrimary: true }, o)));
    el.dispatchEvent(new MouseEvent("mousedown", o));
    if (focusable(el) && el.focus) el.focus();
    el.dispatchEvent(new PointerEvent("pointerup", Object.assign({ pointerType: "mouse", isPrimary: true }, o)));
    el.dispatchEvent(new MouseEvent("mouseup", o));
    el.click();
  }

  function pickByName(els, want) {
    let best = null, bestM = 0;
    for (const el of els) {
      const n = norm(labelOf(el)) || norm(el.getAttribute("value"));
      let m = 0;
      if (n === want) m = 3; else if (n.startsWith(want)) m = 2; else if (n.indexOf(want) >= 0) m = 1;
      if (m > bestM) { best = el; bestM = m; }
    }
    return best;
  }

  function visibleOptions(near) {
    // Options of the popup this widget controls, else any visible ones.
    const id = near && (near.getAttribute("aria-controls") || near.getAttribute("aria-owns"));
    const scope = id ? document.getElementById(id) : null;
    const sel = "[role='option'], [role='menuitem'], [role='menuitemradio'], [role='listbox'] li";
    const pool = Array.from((scope || document).querySelectorAll(sel)).filter(shown);
    return pool.length || !scope ? pool : Array.from(document.querySelectorAll(sel)).filter(shown);
  }

  // select picks an option in a native <select>, a radio group, or a
  // custom listbox/combobox (open it, filter if it is searchable, pick
  // the option), then verifies the widget shows the choice.
  async function select(params) {
    const want = norm(params.option);
    if (!want) return { error: "select: an option is required" };
    const el = resolveTarget(params, { visibleOnly: true, write: true });
    if (el && el.__miss) return miss("select", el);
    const matched = describe(el);
    const done = (got) => ({ content: "selected", data: JSON.stringify({ matched, selected: got }) });

    if (el.tagName === "SELECT") {
      const o = pickByName(Array.from(el.options), want);
      if (!o) return { error: `select: ${matched} has no option ${JSON.stringify(params.option)} (options: ${Array.from(el.options).map((x) => x.text.trim()).join(" | ")})` };
      if (el.focus) el.focus();
      setNative(el, o.value);
      el.dispatchEvent(new Event("input", { bubbles: true }));
      el.dispatchEvent(new Event("change", { bubbles: true }));
      await wait(50);
      const got = valueOf(el);
      if (norm(got) !== norm(o.text)) return { error: `select: ${matched} shows ${JSON.stringify(got)} after choosing ${JSON.stringify(o.text.trim())}` };
      return done(got);
    }

    // A radio group: the target is the group (or any member); choose
    // the member whose label matches.
    const group = el.closest("[role='radiogroup'], fieldset") || (el.matches("[role='radiogroup'], fieldset") ? el : null);
    if (group) {
      const members = Array.from(group.querySelectorAll("[role='radio'], input[type='radio'], label")).filter((m) => m.tagName !== "INPUT" || shown(m));
      const m = pickByName(members, want);
      if (m) {
        realClick(m);
        await wait(50);
        const input = m.tagName === "LABEL" ? m.control : m;
        const ok = input && (input.checked || input.getAttribute("aria-checked") === "true");
        if (!ok) return { error: `select: clicked ${describe(m)} in ${matched} but it is not checked` };
        return done(labelOf(m));
      }
    }

    // Custom listbox/combobox: open, filter if searchable, pick.
    const input = el.tagName === "INPUT" ? el : el.querySelector("input:not([type='hidden'])");
    realClick(el);
    let opts = [];
    for (let i = 0; i < 20 && !(opts = visibleOptions(el)).length; i++) await wait(50);
    let opt = pickByName(opts, want);
    if (!opt && input) {
      if (input.focus) input.focus();
      insertViaEditing(input, params.option) || (setNative(input, params.option),
        input.dispatchEvent(new InputEvent("input", { bubbles: true, inputType: "insertText", data: params.option })));
      for (let i = 0; i < 30 && !(opt = pickByName(visibleOptions(el), want)); i++) await wait(50);
    }
    if (!opt) {
      const seen = visibleOptions(el).slice(0, 12).map((o) => labelOf(o)).join(" | ");
      return { error: `select: no option ${JSON.stringify(params.option)} in ${matched}` + (seen ? ` (visible: ${seen})` : " (no options opened)") };
    }
    const chosen = labelOf(opt);
    realClick(opt);
    await wait(100);
    const shows = norm(valueOf(el) || labelOf(el) || (input && input.value));
    const picked = opt.getAttribute("aria-selected") === "true" && opt.isConnected;
    if (shows.indexOf(norm(chosen)) < 0 && !picked) {
      return { error: `select: chose ${JSON.stringify(chosen)} but ${matched} shows ${JSON.stringify(shows)}` };
    }
    return done(chosen);
  }

  // guardOf is guard.js's verdict on el; a page.js without guard.js loaded
  // refuses rather than guessing.
  // Reads are unmasked except a password input's value.
  function isPasswordInput(el) {
    return !!el && el.tagName === "INPUT" && (el.getAttribute("type") || "").toLowerCase() === "password";
  }

  function guardOf(el) {
    if (!globalThis.__bashyGuard) return { guarded: true, reason: "field:guard-missing", error: "guard.js not loaded" };
    return globalThis.__bashyGuard.inspect(el);
  }

  // guardField is the Go gate's preflight: the verdict on the field a
  // type/keypress would hit, resolved exactly as type resolves it (the
  // focused element when no target is given). It is never sent the text.
  function guardField(params) {
    params = params || {};
    let el;
    if (params.element_id || params.selector || params.match_text) {
      el = resolveTarget(params, { visibleOnly: true, write: true });
      if (el && el.__miss) return miss("guard", el);
    } else {
      // The focused element. Focus inside a child frame answers from that
      // frame: here the active element is the <iframe>, so defer to it.
      el = document.activeElement;
      const top = window.top === window;
      if (el && (el.tagName === "IFRAME" || el.tagName === "FRAME")) return { error: "guard: focus is in a child frame", notfound: true };
      if (!top && (!el || el === document.body)) return { error: "guard: this frame holds no focus", notfound: true };
    }
    return guardOf(el);
  }

  // guardFocus focuses the field for the HUMAN path: the operator types
  // the guarded value into it themselves.
  function guardFocus(params) {
    const el = resolveTarget(params || {}, { visibleOnly: true, write: true });
    if (el && el.__miss) return miss("guard_focus", el);
    if (!globalThis.__bashyGuard) return { error: "guard_focus: guard.js not loaded" };
    if ((params || {}).release) return globalThis.__bashyGuard.releaseFocus(el);
    return globalThis.__bashyGuard.focusForHuman(el);
  }

  // probe counts this frame's matches for selector: all of them, and the
  // ones a user could see. wait_for_selector and keyboard_press route
  // through it so they share click/type's selector grammar.
  function probe(params) {
    let matches;
    try { matches = resolveSelector(document, params.selector); }
    catch (e) { return { error: `${JSON.stringify(params.selector)} is not a valid selector: ${String((e && e.message) || e)}` }; }
    return { matches: matches.length, visible: matches.filter(shown).length };
  }

  // dispatch fires a named event at window, document or the first element
  // matching selector. Nothing is compiled from a string (CSP-safe).
  function dispatch(params) {
    const name = String(params.event || "");
    let detail = null;
    if (params.detail) { try { detail = JSON.parse(params.detail); } catch (_) { detail = params.detail; } }
    let target = window, where = "window";
    if (params.selector === "document") { target = document; where = "document"; }
    else if (params.selector) {
      let matches;
      try { matches = resolveSelector(document, params.selector); }
      catch (e) { return { error: `dispatch_event: ${JSON.stringify(params.selector)} is not a valid selector` }; }
      if (!matches.length) return { error: `dispatch_event: no element matches ${JSON.stringify(params.selector)}`, notfound: true };
      target = matches[0]; where = params.selector;
    }
    const ev = detail === null
      ? new Event(name, { bubbles: true, cancelable: true })
      : new CustomEvent(name, { bubbles: true, cancelable: true, detail });
    const notCancelled = target.dispatchEvent(ev);
    return {
      content: `dispatched ${name} on ${where}`,
      data: JSON.stringify({ event: name, target: where, default_prevented: !notCancelled }),
    };
  }

  function deepActive() {
    let active = document.activeElement;
    while (active && active.shadowRoot && active.shadowRoot.activeElement) active = active.shadowRoot.activeElement;
    return active;
  }

  // keySynthetic is the untrusted fallback for keyboard_press: it targets the
  // deepest focused element (through open shadow roots), never the shadow host.
  function keySynthetic(params) {
    const key = params.key;
    const mods = new Set((params.modifiers || []).map((m) => String(m).toLowerCase()));
    const opts = {
      key: key,
      code: key.length === 1 ? "Key" + key.toUpperCase() : key,
      bubbles: true,
      cancelable: true,
      composed: true,
      shiftKey: mods.has("shift"),
      ctrlKey: mods.has("control") || mods.has("ctrl"),
      altKey: mods.has("alt"),
      metaKey: mods.has("meta") || mods.has("cmd") || mods.has("command"),
    };
    const target = deepActive() || document.body;
    target.dispatchEvent(new KeyboardEvent("keydown", opts));
    target.dispatchEvent(new KeyboardEvent("keypress", opts));
    if (key === "Enter" && target.form) {
      try { target.form.requestSubmit ? target.form.requestSubmit() : target.form.submit(); } catch (_) { /* ignore */ }
    }
    target.dispatchEvent(new KeyboardEvent("keyup", opts));
    return { ok: true };
  }

  // keyFocus focuses the single visible match of selector and confirms it
  // holds focus; the caller sends no key unless this answers ok.
  function keyFocus(params) {
    let matches;
    try { matches = resolveSelector(document, params.selector); }
    catch (e) { return { error: `keyboard_press: ${JSON.stringify(params.selector)} is not a valid selector` }; }
    const visible = matches.filter(shown);
    if (visible.length !== 1) return { error: `keyboard_press: selector ${JSON.stringify(params.selector)} matches ${visible.length} visible elements` };
    const el = visible[0];
    if (el.focus) el.focus();
    if (deepActive() !== el) return { error: `keyboard_press: ${JSON.stringify(params.selector)} did not take focus` };
    return { ok: true };
  }

  // scrollTargetScroller finds what an addressed scroll must move: the
  // nearest scrollable ancestor of el, or el itself when it scrolls.
  // The walk crosses into the host document when el lives in a
  // same-origin frame (via frameElement); otherwise the window scrolls.
  function scrollTargetScroller(el) {
    let node = el;
    while (node && node.nodeType === Node.ELEMENT_NODE) {
      const view = node.ownerDocument.defaultView || window;
      let oy = "";
      try { oy = view.getComputedStyle(node).overflowY; } catch (_) { oy = ""; }
      if ((oy === "auto" || oy === "scroll") && node.scrollHeight > node.clientHeight + 1) {
        return { node, view };
      }
      if (node.parentElement) {
        node = node.parentElement;
        continue;
      }
      // Inside a shadow tree the top element has no parentElement: the
      // walk continues from the shadow host.
      const rootNode = node.getRootNode && node.getRootNode();
      if (rootNode && rootNode.host && rootNode.host.nodeType === Node.ELEMENT_NODE) {
        node = rootNode.host;
        continue;
      }
      // Top of this document: continue from the host <iframe>, if any.
      const frame = node.ownerDocument.defaultView && node.ownerDocument.defaultView.frameElement;
      node = frame || null;
    }
    return { node: null, view: window };
  }

  function scroll(params) {
    params = params || {};
    let amount = params.amount || 500;
    if (params.direction === "up") amount = -amount;
    if (!(params.selector || params.element_id || params.match_text)) {
      window.scrollBy(0, amount);
      return { content: `scrolled to ${window.scrollY}`, data: String(window.scrollY) };
    }
    // An addressed scroll moves the panel, never blindly the window:
    // resolveTarget without visibleOnly — scrolling an off-screen
    // element's container into motion is the point.
    const el = resolveTarget(params, {});
    if (el && el.__miss) return miss("scroll", el);
    const scroller = scrollTargetScroller(el);
    if (!scroller.node) {
      window.scrollBy(0, amount);
      return { content: `scrolled to ${window.scrollY}`, data: String(window.scrollY) };
    }
    scroller.node.scrollTop += amount;
    const top = scroller.node.scrollTop, left = scroller.node.scrollLeft;
    const what = describe(scroller.node);
    return {
      content: `scrolled ${what} to ${top}`,
      data: JSON.stringify({ scrolled: what, top, left }),
    };
  }

  // text reads visible text without compiling page script, so a strict
  // Content-Security-Policy (no 'unsafe-eval') does not block it: the
  // extension runs this from its isolated world, CDP from an isolated
  // world of its own. With no address it reads the page (or the scope
  // root); with one it reads the addressed element. A password input's
  // value is never returned — the field reads as its name only, the
  // same suppression extract applies to its listings.
  function text(params) {
    params = params || {};
    if (!(params.selector || params.element_id || params.match_text)) {
      const root = params.scope ? scopeRoot(params) : document;
      if (!root) return { error: `text: scope ${JSON.stringify(params.scope)} not found`, notfound: true };
      const at = root === document ? document.body : root;
      return { content: at ? visibleTextOf(at) : "" };
    }
    const el = resolveTarget(params, {});
    if (el && el.__miss) return miss("text", el);
    if (isPasswordInput(el)) {
      return { content: nameOf(el), data: JSON.stringify({ matched: describe(el), suppressed: "password" }) };
    }
    return { content: visibleTextOf(el), data: JSON.stringify({ matched: describe(el) }) };
  }

  // notRendered: the element or a flat-tree ancestor is display:none, or the
  // page hides the whole frame (its styles then look normal from inside, but
  // even the root element has no box). innerText on such a root returns its
  // textContent (the spec's not-being-rendered case), which would leak
  // hidden-only text and script source.
  function notRendered(el) {
    const top = el.ownerDocument.documentElement;
    if (top && !top.getClientRects().length) return true;
    for (let n = el; n && n.nodeType === Node.ELEMENT_NODE;
      n = n.parentElement || (n.getRootNode && n.getRootNode().host) || null) {
      const view = n.ownerDocument.defaultView || window;
      try { if (view.getComputedStyle(n).display === "none") return true; } catch (_) { /* detached */ }
    }
    return false;
  }

  // renderedTextOf is the fallback for roots without innerText (SVG):
  // text nodes only, skipping hidden subtrees.
  function renderedTextOf(root) {
    const parts = [];
    const walk = (n) => {
      if (n.nodeType === Node.TEXT_NODE) { parts.push(n.nodeValue); return; }
      if (n.nodeType !== Node.ELEMENT_NODE || /^(script|style)$/i.test(n.localName)) return;
      const view = n.ownerDocument.defaultView || window;
      let cs = null;
      try { cs = view.getComputedStyle(n); } catch (_) { cs = null; }
      if (cs && (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse")) return;
      for (const c of n.childNodes) walk(c);
    };
    walk(root);
    return parts.join("").replace(/\s+/g, " ").trim();
  }

  function visibleTextOf(root) {
    if (notRendered(root)) return "";
    // innerText is the RENDERED text (hidden subtrees excluded). An
    // empty string is an answer, never a reason to fall back to
    // textContent, which includes hidden text. Roots without innerText
    // (SVG) are read by a hidden-skipping walk instead.
    let s;
    try { s = root.innerText; } catch (_) { s = undefined; }
    if (typeof s !== "string") s = renderedTextOf(root);
    // Input values are not rendered text, so they never appear here;
    // an addressed password input is suppressed by text() above.
    return String(s).replace(/\s+$/g, "");
  }

  // shotLayout/shotSet/shotRestore tile a full-page capture with inner
  // scroll areas stitched in. The SAME functions drive the CDP stitcher
  // (probe/solo, over a persistent isolated world) and the live
  // extension (callPage in its isolated world), so both modes tile the
  // same geometry: viewport, document size, scroll, and every inner
  // scroll panel (open shadow roots included; cross-frame panels are
  // captured at their current scroll, like the legacy path).
  //
  // The panel cache lives on this world's globalThis.__bashyShot — one
  // stitch per world at a time. shotLayout first restores a previous
  // cache (a stitch that died mid-tile must not strand hidden fixed
  // elements), then rebuilds it. Scrolls apply with behavior "instant"
  // so a smooth-scrolling page still lands exactly where asked; every
  // set reports the ACTUAL positions, because a page that snaps scroll
  // is detected, not assumed.
  const SHOT_MAX_PANELS = 8;
  const SHOT_SLACK = 4;   // px: rounding, not hidden rows
  const SHOT_QUIET_MS = 100;

  function shotPanelsIn(root, out) {
    const els = root.querySelectorAll("*");
    for (const el of els) {
      if (el.shadowRoot) shotPanelsIn(el.shadowRoot, out);
      let cs;
      try { cs = (el.ownerDocument.defaultView || window).getComputedStyle(el); } catch (_) { continue; }
      if (cs.display === "none" || cs.visibility === "hidden") continue;
      const oy = cs.overflowY;
      if (oy !== "auto" && oy !== "scroll" && oy !== "overlay") continue;
      if (el.scrollHeight <= el.clientHeight + SHOT_SLACK) continue;
      const r = el.getBoundingClientRect();
      if (r.width < 4 || r.height < 4) continue;
      out.push(el);
    }
  }

  function shotArea(el) {
    const r = el.getBoundingClientRect();
    return r.width * r.height;
  }

  // shotMain: an area this big is what the page is about, so rows missing
  // from it make a full-page capture wrong. A smaller one (a list box, a
  // code block) may stay at its current scroll.
  function shotMain(area) {
    return area >= (window.innerWidth * window.innerHeight) / 4;
  }

  // shotPick chooses the panels to stitch, outermost ones and the biggest
  // first, and names a main area that this leaves out, if any.
  function shotPick(all) {
    const inside = (el) => all.some((o) => {
      if (o === el) return false;
      for (let n = el; n; n = n.parentElement || (n.getRootNode().host || null)) if (n === o) return true;
      return false;
    });
    const outer = all.filter((el) => !inside(el));
    const kept = new Set(outer.slice().sort((a, b) => shotArea(b) - shotArea(a)).slice(0, SHOT_MAX_PANELS));
    let missed = "";
    for (const el of all) {
      if (!kept.has(el) && shotMain(shotArea(el))) { missed = `${describe(el)} scrolls inside another scroll area`; break; }
    }
    for (const f of missed ? [] : deepElements(document, "iframe, frame")) {
      let doc = null;
      try { doc = f.contentDocument; } catch (_) { /* another site: the extension asks its own copy */ }
      if (doc && shotMain(shotArea(f)) && shotHides(doc)) { missed = "a frame scrolls by itself"; break; }
    }
    return { panels: outer.filter((el) => kept.has(el)), missed };
  }

  // shotHides: does doc have rows below its own fold?
  function shotHides(doc) {
    const de = doc.documentElement;
    if (de && de.scrollHeight > de.clientHeight + SHOT_SLACK) return true;
    const found = [];
    shotPanelsIn(doc, found);
    return found.some((el) => shotMain(shotArea(el)));
  }

  // shotFrame answers for one frame: its size and whether it hides rows.
  function shotFrame() {
    return { area: window.innerWidth * window.innerHeight, hides: shotHides(document) };
  }

  function shotDocHeight() {
    const de = document.documentElement;
    return Math.max(de ? de.scrollHeight : 0, document.body ? document.body.scrollHeight : 0, window.innerHeight || 0);
  }

  function shotRestoreCache() {
    const c = globalThis.__bashyShot;
    if (!c) return;
    try {
      if (c.observer) c.observer.disconnect();
      const s = c.saved;
      if (s) {
        try { window.scrollTo(s.x, s.y); } catch (_) { /* gone */ }
        for (let i = 0; i < s.panels.length && i < c.panels.length; i++) {
          try { c.panels[i].scrollTop = s.panels[i].st; c.panels[i].scrollLeft = s.panels[i].sl; } catch (_) { /* mutated */ }
        }
      }
      for (const pair of c.fixed) { try { pair[0].style.display = pair[1]; } catch (_) { /* gone */ } }
    } finally {
      globalThis.__bashyShot = undefined;
    }
  }

  function shotLayout() {
    shotRestoreCache();
    let found = [], missed = "";
    try {
      shotPanelsIn(document, found);
      ({ panels: found, missed } = shotPick(found));
    } catch (_) { /* detached */ }
    const vw = window.innerWidth || 0, vh = window.innerHeight || 0;
    const de = document.documentElement;
    const docW = Math.max(de ? de.scrollWidth : 0, document.body ? document.body.scrollWidth : 0, vw);
    const docH = shotDocHeight();
    const panels = found.map((el) => {
      const r = el.getBoundingClientRect();
      return {
        x: Math.round(r.left + window.scrollX), y: Math.round(r.top + window.scrollY),
        w: Math.round(r.width), h: Math.round(r.height),
        sh: el.scrollHeight, sw: el.scrollWidth, st: el.scrollTop, sl: el.scrollLeft,
      };
    });
    const saved = {
      x: Math.round(window.scrollX), y: Math.round(window.scrollY),
      panels: panels.map((p) => ({ st: p.st, sl: p.sl })),
    };
    const fixed = [];
    try {
      for (const el of document.querySelectorAll("*")) {
        let cs;
        try { cs = getComputedStyle(el); } catch (_) { continue; }
        // Fixed elements would repeat on every tile; hide them for the
        // stitch (restored with everything else).
        if (cs.position === "fixed") { fixed.push([el, el.style.display]); el.style.display = "none"; }
      }
    } catch (_) { /* detached */ }
    const cache = { panels: found, fixed, saved, docH, heights: panels.map((p) => p.sh), at: null, touched: performance.now() };
    try {
      cache.observer = new MutationObserver(() => { cache.touched = performance.now(); });
      for (const r of openRoots(document)) cache.observer.observe(r, { childList: true, attributes: true, characterData: true, subtree: true });
    } catch (_) { cache.observer = null; }
    globalThis.__bashyShot = cache;
    return {
      dpr: window.devicePixelRatio || 1, vw, vh, docW, docH,
      x: saved.x, y: saved.y, panels, missed,
    };
  }

  function shotWhere(c, p) {
    const el = p >= 0 && c ? c.panels[p] : null;
    return { x: Math.round(window.scrollX), y: Math.round(window.scrollY), pst: el ? Math.round(el.scrollTop) : -1 };
  }

  // shotAt answers where the page is NOW, after the caller gave it a moment
  // to react to shotSet's scroll: a page can jump back, or draw the new rows
  // only then (busy: it is still changing). Growing changes the geometry the
  // whole stitch is planned on, so it is an error, and the caller may retry.
  function shotAt(s) {
    const p = s && s.p >= 0 ? s.p : -1;
    const c = globalThis.__bashyShot;
    const at = shotWhere(c, p);
    if (!c) return at;
    if (shotDocHeight() > c.docH + SHOT_SLACK || c.panels.some((el, i) => el.scrollHeight > c.heights[i] + SHOT_SLACK)) {
      return { error: "the page grew while it was captured", retry: true };
    }
    at.busy = performance.now() - c.touched < SHOT_QUIET_MS;
    c.at = { p, at };
    return at;
  }

  function shotSet(s) {
    s = s || {};
    const last = globalThis.__bashyShot && globalThis.__bashyShot.at;
    if (last) {
      // The tile taken since shotAt is only right if nothing moved.
      const now = shotWhere(globalThis.__bashyShot, last.p);
      globalThis.__bashyShot.at = null;
      if (now.x !== last.at.x || now.y !== last.at.y || now.pst !== last.at.pst) return { error: "the page scrolled by itself while it was captured" };
    }
    try { window.scrollTo({ left: s.x || 0, top: s.y || 0, behavior: "instant" }); }
    catch (_) { try { window.scrollTo(s.x || 0, s.y || 0); } catch (_) { /* gone */ } }
    let pst = -1;
    const c = globalThis.__bashyShot;
    if (s.p >= 0 && c && c.panels[s.p]) {
      const el = c.panels[s.p];
      try {
        if (el.scrollTo) el.scrollTo({ top: s.pt || 0, behavior: "instant" });
        else el.scrollTop = s.pt || 0;
      } catch (_) { try { el.scrollTop = s.pt || 0; } catch (_) { /* gone */ } }
      try { pst = Math.round(el.scrollTop); } catch (_) { /* gone */ }
    }
    return { x: Math.round(window.scrollX), y: Math.round(window.scrollY), pst };
  }

  function shotRestore(s) {
    if (s && globalThis.__bashyShot) {
      // The caller hands back the saved layout; align it with the live
      // cache (same order shotLayout built) and restore through it.
      globalThis.__bashyShot.saved = {
        x: s.x || 0, y: s.y || 0,
        panels: (s.panels || []).map((p) => ({ st: p.st || 0, sl: p.sl || 0 })),
      };
    }
    shotRestoreCache();
    return { ok: true };
  }

  globalThis.__bashyPage = {
    version: VERSION,
    extract, count, click, type, select, scroll, text, readTyped, focusTarget, guardField, guardFocus, guardFill, guardVerify,
    resolveSelector, probe, dispatch, keyFocus, keySynthetic, shotLayout, shotSet, shotAt, shotFrame, shotRestore,
  };
})();
