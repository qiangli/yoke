// Shared round Today-chat link for Team and Messages.
window.bashyChatLink = function chatLink(target, members, onOpen) {
  const list = Array.isArray(members) ? members : [];
  const name = typeof target === 'string' ? target : target && target.name;
  if (!name || name === 'all') return null;
  // A duplicate one-shot must not hide an interactive session.
  let m = list.find(x => x && x.name === name && x.window && !x.one_shot);
  if (!m) {
    if (typeof target === 'string') {
      m = list.find(x => x && x.name === name && !x.one_shot) ||
          list.find(x => x && x.name === name && x.window) ||
          list.find(x => x && x.name === name);
    } else {
      m = target;
    }
  }
  if (!m || (!m.window && !m.agent_key)) return null;

  const label = 'Open chat with ' + (m.nick || m.name);
  const link = document.createElement('a');
  link.className = 'conversation-link tm-chat';
  link.title = label;
  link.setAttribute('aria-label', label);

  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.9');
  svg.setAttribute('stroke-linecap', 'round');
  svg.setAttribute('stroke-linejoin', 'round');
  const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  path.setAttribute('d', 'M21 15a4 4 0 0 1-4 4H8l-5 3V7a4 4 0 0 1 4-4h10a4 4 0 0 1 4 4z');
  svg.append(path);
  link.append(svg);

  const u = new URL('today/', document.baseURI);
  u.searchParams.set('seat', m.window ? 'window:' + m.window : 'member:' + m.agent_key);
  link.href = u.href;
  link.onclick = (e) => {
    e.stopPropagation();
    try {
      sessionStorage.setItem('today.chat', 'open');
      sessionStorage.setItem('today.beside', location.pathname);
      if (onOpen) onOpen();
    } catch {}
  };
  return link;
};

// One function turns chat text into links, for Chat, groups and Messages on
// every device. Only http, https and bashy:// addresses become links. A link
// shows its true address, opens only when tapped (in a new tab, without
// opener or referrer) and nothing is fetched or previewed. Other schemes, a
// user name before the host, control or invisible characters and paths stay
// plain text. Punctuation that ends a sentence is not part of the address.
(function () {
  // Candidates: a Markdown link [text](address) or a bare address.
  const candidate = /\[([^\]\n]{1,200})\]\(([^\s()]+)\)|\b(?:https?|bashy):\/\/[^\s<>"'`]+/gi;
  // C0/C1 controls, zero-width and direction marks, word joiners, BOM.
  const hidden = /[\u0000-\u001f\u007f-\u009f\u00ad\u061c\u115f\u1160\u180e\u200b-\u200f\u202a-\u202e\u2060-\u206f\u3164\ufe00-\ufe0f\ufeff\uffa0]/;

  function trimEnd(s) {
    for (;;) {
      const c = s.slice(-1);
      if (!c) return s;
      if (".,;:!?'\"*_".includes(c)) { s = s.slice(0, -1); continue; }
      const pairs = { ")": "(", "]": "[", "}": "{", ">": "<" };
      if (pairs[c] && s.split(c).length > s.split(pairs[c]).length) { s = s.slice(0, -1); continue; }
      return s;
    }
  }

  // linkTarget answers the address a link may carry and the text that shows
  // it, or null where the text must stay text.
  function linkTarget(raw) {
    const s = String(raw == null ? "" : raw);
    if (!s || s.length > 2048 || hidden.test(s) || !/^(?:https?|bashy):\/\//i.test(s)) return null;
    let u;
    try { u = new URL(s); } catch (_) { return null; }
    if (!/^(?:https?|bashy):$/.test(u.protocol) || !u.hostname || u.username || u.password) return null;
    // A look-alike host is shown in its true (punycode) form.
    const href = u.href;
    const shown = href === s || href === s + "/" ? s : href;
    return { href, shown };
  }

  function anchor(target, label) {
    const a = document.createElement("a");
    a.href = target.href;
    a.textContent = label && label !== target.shown && label !== target.href ? label + " (" + target.shown + ")" : target.shown;
    a.target = "_blank";
    a.rel = "noopener noreferrer";
    return a;
  }

  function linkText(parent, text) {
    const src = String(text == null ? "" : text);
    let last = 0;
    let m;
    candidate.lastIndex = 0;
    while ((m = candidate.exec(src)) !== null) {
      let raw = m[0];
      let a = null;
      if (m[1] !== undefined) {
        const t = linkTarget(m[2]);
        if (t && !hidden.test(m[1])) a = anchor(t, m[1]);
      } else {
        raw = trimEnd(raw);
        candidate.lastIndex = m.index + raw.length;
        const t = linkTarget(raw);
        if (t) a = anchor(t);
      }
      if (!a) continue;
      if (m.index > last) parent.append(document.createTextNode(src.slice(last, m.index)));
      parent.append(a);
      last = m.index + raw.length;
    }
    if (last < src.length) parent.append(document.createTextNode(src.slice(last)));
    return parent;
  }

  // linkDrawn finishes HTML another renderer drew (Markdown answers): each of
  // its links is checked and shows its address, and addresses in its plain
  // text become links the same way. Code stays as written.
  function linkDrawn(root) {
    for (const a of Array.from(root.querySelectorAll("a"))) {
      const t = linkTarget(a.getAttribute("href"));
      if (!t) { a.replaceWith(document.createTextNode(a.textContent)); continue; }
      a.replaceWith(anchor(t, a.textContent));
    }
    const walk = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    const texts = [];
    while (walk.nextNode()) {
      if (!walk.currentNode.parentElement?.closest("a,code,pre")) texts.push(walk.currentNode);
    }
    for (const n of texts) {
      const f = linkText(document.createDocumentFragment(), n.data);
      if (f.childNodes.length !== 1 || f.firstChild.nodeType !== Node.TEXT_NODE) n.replaceWith(f);
    }
    return root;
  }

  // refuseFiles keeps files out of a composer: a dropped or pasted file is
  // refused with one sentence; pasted text is kept.
  const refusal = "Send a link or a path instead";
  function refuseFiles(input, say) {
    const hasFiles = (dt) => !!dt && (dt.files?.length > 0 || Array.from(dt.items || []).some((i) => i.kind === "file"));
    input.addEventListener("dragover", (e) => { if (hasFiles(e.dataTransfer)) { e.preventDefault(); e.dataTransfer.dropEffect = "none"; } });
    input.addEventListener("drop", (e) => { if (hasFiles(e.dataTransfer)) { e.preventDefault(); say(refusal); } });
    input.addEventListener("paste", (e) => {
      if (!hasFiles(e.clipboardData)) return;
      say(refusal);
      if (!e.clipboardData.getData("text/plain")) e.preventDefault();
    });
  }

  window.bashyLinkTarget = linkTarget;
  window.bashyLinkText = linkText;
  window.bashyLinkDrawn = linkDrawn;
  window.bashyRefuseFiles = refuseFiles;
})();
