(function () {
  'use strict';

  const ALLOWED_CALLS = new Set([
    'today.read',
    'view.read',
    'apps.read',
    'clipboard.copy',
    'size'
  ]);
  const REFRESH_MS = 15000;

  const frame = document.getElementById('today-feed-frame');
  const statusEl = document.getElementById('today-status');
  const noticeEl = document.getElementById('today-feed-notice');
  const fallbackEl = document.getElementById('today-feed-fallback');
  const needsEl = document.getElementById('today-needs');

  let refusedCount = 0;
  let fallbackShown = false;
  let defaultsGroup = '';
  let lastRecordDigest = '';
  let feedHTML = '';

  function bumpRefused() {
    refusedCount += 1;
    if (frame) frame.dataset.bridgeRefused = String(refusedCount);
    window.todayBridgeRefused = refusedCount;
  }

  function reply(msg, result, errText) {
    if (!frame || !frame.contentWindow || msg.id === undefined) return;
    const out = { bridge: 'today', id: msg.id };
    if (errText) out.error = errText;
    else out.result = result;
    frame.contentWindow.postMessage(out, '*');
  }

  async function readJSON(url) {
    const res = await fetch(url, { cache: 'no-store', credentials: 'same-origin' });
    if (!res.ok) throw new Error('HTTP ' + res.status);
    return res.json();
  }

  function addText(parent, tag, text) {
    const el = document.createElement(tag);
    if (text !== undefined && text !== null) el.textContent = String(text);
    parent.append(el);
    return el;
  }

  // stripCoreOwned removes what the core page draws itself: the needs_you
  // section and every item's command answers. If any need is open, caught_up
  // is cleared so "You are caught up" never appears beside an open need.
  function stripCoreOwned(doc) {
    if (!doc || typeof doc !== 'object') return doc;
    const srcSections = Array.isArray(doc.sections) ? doc.sections : [];
    let hasOpenNeed = false;
    const sections = [];
    for (const sec of srcSections) {
      if (sec && sec.id === 'needs_you') {
        if (Array.isArray(sec.items) && sec.items.length > 0) hasOpenNeed = true;
        continue;
      }
      if (!sec || typeof sec !== 'object') continue;
      const items = Array.isArray(sec.items)
        ? sec.items.map(function (item) {
            if (!item || typeof item !== 'object') return item;
            const copy = Object.assign({}, item);
            delete copy.answers;
            if (typeof copy.next === 'string' && /^\s*bashy\b/.test(copy.next)) {
              delete copy.next;
            }
            return copy;
          })
        : [];
      sections.push(Object.assign({}, sec, { items: items }));
    }
    const out = Object.assign({}, doc, { sections: sections });
    if (hasOpenNeed) out.caught_up = '';
    return out;
  }

  function renderFallbackDoc(rawDoc) {
    if (!fallbackEl) return;
    const doc = stripCoreOwned(rawDoc);
    fallbackEl.replaceChildren();
    if (doc.stats) addText(fallbackEl, 'p', doc.stats);
    for (const section of doc.sections || []) {
      const sec = addText(fallbackEl, 'section');
      addText(sec, 'h2', section.title);
      for (const item of section.items || []) {
        const row = addText(sec, 'article');
        addText(row, 'strong', item.title);
        if (item.summary) addText(row, 'p', item.summary);
      }
    }
    if (doc.caught_up) addText(fallbackEl, 'p', doc.caught_up);
  }

  async function showFallback(reason) {
    if (fallbackShown) return;
    fallbackShown = true;
    if (noticeEl) {
      noticeEl.textContent = reason || 'Your Today page needs an update. Showing the standard view for now.';
      noticeEl.dataset.command = 'bashy today install --base';
      noticeEl.hidden = false;
    }
    if (frame) frame.hidden = true;
    if (!fallbackEl) return;
    fallbackEl.hidden = false;
    fallbackEl.replaceChildren();
    try {
      const doc = await readJSON('today/data.json');
      renderFallbackDoc(doc);
    } catch (e) {
      addText(fallbackEl, 'p', 'Could not load Today right now. Reload this page to try again.');
    }
  }

  window.addEventListener('message', async function (ev) {
    const msg = ev.data;
    if (!msg || typeof msg !== 'object') return;

    // Only accept messages from the sandboxed feed frame's own window.
    if (!frame || ev.source !== frame.contentWindow) {
      if (msg.bridge === 'today') bumpRefused();
      return;
    }

    if (msg.bridge !== 'today' || typeof msg.call !== 'string' || !ALLOWED_CALLS.has(msg.call)) {
      bumpRefused();
      reply(msg, null, 'refused: call not allowed');
      return;
    }

    try {
      switch (msg.call) {
        case 'today.read': {
          const doc = await readJSON('today/data.json');
          if (statusEl && doc.stats) statusEl.textContent = doc.stats;
          reply(msg, stripCoreOwned(doc));
          return;
        }
        case 'view.read': {
          const personal = await readJSON('today/view.json');
          if (!defaultsGroup) {
            reply(msg, personal);
            return;
          }
          const inherited = await readJSON(encodeURIComponent(defaultsGroup) + '/view.json').catch(function () {
            return {};
          });
          reply(msg, Object.assign({}, inherited, personal));
          return;
        }
        case 'apps.read': {
          const list = await readJSON('api/apps');
          const names = (list.apps || [])
            .filter(function (a) { return a && a.available && a.status === 'ready'; })
            .map(function (a) { return a.name; });
          reply(msg, names);
          return;
        }
        case 'clipboard.copy': {
          const active = !!(navigator.userActivation && navigator.userActivation.isActive);
          if (!active) {
            bumpRefused();
            reply(msg, null, 'refused: clipboard copy requires a click');
            return;
          }
          if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
            await navigator.clipboard.writeText(String(msg.text || ''));
          }
          reply(msg, { ok: true });
          return;
        }
        case 'size': {
          const h = Number(msg.height);
          if (h === 0) {
            await showFallback('Your Today page needs an update. Showing the standard view for now.');
            return;
          }
          if (Number.isFinite(h) && h > 0) {
            frame.style.height = Math.max(120, Math.min(8000, Math.ceil(h))) + 'px';
          }
          return;
        }
      }
    } catch (err) {
      reply(msg, null, String(err && err.message || err));
    }
  });

  function loadNeeds() {
    if (!needsEl || !window.bashyBoard || typeof window.bashyBoard.renderNeeds !== 'function') return;
    readJSON('api/sprint')
      .then(function (board) {
        window.bashyBoard.renderNeeds(board, needsEl, loadNeeds, { plain: true });
      })
      .catch(function () {});
  }

  function recordDigest(doc) {
    if (!doc || typeof doc !== 'object') return JSON.stringify(doc);
    const stable = Object.assign({}, doc);
    delete stable.generated_at;
    delete stable.last_seen;
    return JSON.stringify(stable);
  }

  function loadStatus(refreshFrameOnChange) {
    readJSON('today/data.json')
      .then(function (doc) {
        if (statusEl && doc.stats) statusEl.textContent = doc.stats;
        const digest = recordDigest(doc);
        if (refreshFrameOnChange && lastRecordDigest && digest !== lastRecordDigest) {
          if (fallbackShown) {
            renderFallbackDoc(doc);
          } else if (frame && feedHTML) {
            frame.srcdoc = feedHTML;
          }
        }
        lastRecordDigest = digest;
      })
      .catch(function () {});
  }

  async function loadFeed() {
    if (!frame) return;
    try {
      const res = await fetch('today/feed', { cache: 'no-store', credentials: 'same-origin' });
      if (!res.ok) {
        await showFallback('Could not load your Today page. Showing the standard view for now.');
        frame.dataset.loaded = '1';
        return;
      }
      defaultsGroup = (res.headers.get('X-Today-Defaults') || '').trim();
      feedHTML = await res.text();
      frame.srcdoc = feedHTML;
      frame.dataset.loaded = '1';
    } catch (e) {
      await showFallback('Could not load your Today page. Showing the standard view for now.');
      frame.dataset.loaded = '1';
    }
  }

  window.todayRefresh = function () { loadStatus(true); };

  loadNeeds();
  loadStatus(false);
  loadFeed();

  setInterval(function () {
    if (document.hidden) return;
    loadNeeds();
    loadStatus(true);
  }, REFRESH_MS);
})();
