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

  let frame = document.getElementById('today-feed-frame');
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

  function showStats(text) {
    if (statusEl) statusEl.show(text);
  }

  function replyTo(win, msg, result, errText) {
    if (!win || msg.id === undefined) return;
    const out = { bridge: 'today', id: msg.id };
    if (errText) out.error = errText;
    else out.result = result;
    win.postMessage(out, '*');
  }

  function reply(msg, result, errText) {
    if (frame) replyTo(frame.contentWindow, msg, result, errText);
  }

  async function readJSON(url) {
    const res = await fetch(url, { cache: 'no-store', credentials: 'same-origin' });
    if (!res.ok) throw new Error('HTTP ' + res.status);
    return res.json();
  }

  // A pushed record can contain hub links. Resolve app destinations at
  // the console that displays it, using only its available, ready mounts.
  const destinations = new Map();
  window.todayPages = readJSON('api/apps').then(data => {
    for (const app of data.apps || []) {
      if (!app.available || app.status !== 'ready' || !/^[a-z][a-z0-9-]*$/.test(app.name)) continue;
      destinations.set(app.name, new URL(app.name + '/', document.baseURI).href);
      // Shape is a per-app panel. The bare /shape/ serves the launcher.
      if (app.name === 'today' && app.launch_path === '/shape/today/') {
        destinations.set('shape', new URL('shape/today/', document.baseURI).href);
      }
    }
  }).catch(()=>{}).then(()=>{
    for (const name of ['sprint', 'team']) {
      for (const link of document.querySelectorAll('#today-nav a[href="' + name + '/"]')) link.hidden = !destinations.has(name);
    }
    // Only pages this console serves now get a link.
    const sprint = destinations.get('sprint');
    if (statusEl && sprint) statusEl.links = { agent: sprint, sprint: sprint, todo: sprint, 'quota left': sprint + '#quota', decision: sprint + '#needs' };
    return destinations;
  });

  function localLink(raw) {
    if(!raw)return '';
    try {
      const path=new URL(raw,document.baseURI).pathname;
      if(path==='/periscope/')return new URL('./',document.baseURI).href;
      const key=/^\/(?:view\/)?([a-z][a-z0-9-]*)\/?$/.exec(path)?.[1];
      return destinations.get(key)||'';
    } catch {return ''}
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
            const url=localLink(copy.link);
            if(url)copy.link=url;
            else delete copy.link;
            if (typeof copy.next === 'string' && /^\s*bashy\b/.test(copy.next)) {
              delete copy.next;
            }
            return copy;
          })
        : [];
      sections.push(Object.assign({}, sec, { items: items }));
    }
    const out = Object.assign({}, doc, { sections: sections });
    // The shell keeps readings visible even when the feed is closed.
    delete out.stats;
    if(Array.isArray(doc.links))out.links=doc.links.flatMap(link=>{
      const url=localLink(link?.url);
      return url?[{label:link.label,url}]:[];
    });
    if (hasOpenNeed) out.caught_up = '';
    return out;
  }

  function renderFallbackDoc(rawDoc) {
    if (!fallbackEl) return;
    const doc = stripCoreOwned(rawDoc);
    fallbackEl.replaceChildren();
    showStats(rawDoc.stats);
    for (const section of doc.sections || []) {
      const sec = addText(fallbackEl, 'section');
      addText(sec, 'h2', section.title);
      for (const item of section.items || []) {
        const row = addText(sec, 'article');
        addText(row, 'strong', item.title);
        if (item.summary) addText(row, 'p', item.summary);
        if (item.link) addText(row, 'a', 'Open ' + item.title).href = item.link;
      }
    }
    if (doc.caught_up) addText(fallbackEl, 'p', doc.caught_up);
  }

  async function showFallback(reason) {
    if (fallbackShown) return;
    fallbackShown = true;
    if (noticeEl) {
      noticeEl.textContent = reason || 'Your Brief page needs an update. Showing the standard view for now.';
      noticeEl.dataset.command = 'bashy brief install --base';
      noticeEl.hidden = false;
    }
    if (frame) frame.hidden = true;
    if (!fallbackEl) return;
    fallbackEl.hidden = false;
    fallbackEl.replaceChildren();
    try {
      const doc = await readJSON('today/data.json');
      await window.todayPages;
      renderFallbackDoc(doc);
    } catch (e) {
      addText(fallbackEl, 'p', 'Could not load Brief right now. Reload this page to try again.');
    }
  }

  window.addEventListener('message', async function (ev) {
    const msg = ev.data;
    if (!msg || typeof msg !== 'object') return;

    const isStaging = !!(stagingFrame && ev.source === stagingFrame.contentWindow);
    if (isStaging && msg.bridge === 'today' && msg.call === 'today.read') stagingReadRequested = true;
    if (isStaging && msg.bridge === 'today' && msg.call && msg.call !== 'size') stagingLastRead = Date.now();
    if (isStaging && msg.bridge === 'today' && msg.call === 'size' && Number(msg.height) > 0) {
      stagingSize = Number(msg.height);
      // Order at the parent is not order in the frame: only a size the
      // frame sent after its read was answered (reads count) counts, or
      // a size the page sent itself after its own work.
      if (((Number(msg.reads) || 0) >= 1 && (Number(msg.waiting) || 0) === 0) || !msg.auto) {
        finishSwap(stagingSize);
      } else if (!stagingReadRequested && !stagingGrace) {
        // A page that never asks for the data read keeps the 700 ms rule,
        // counted from its last read of any kind.
        const check = function () {
          stagingGrace = null;
          if (!stagingFrame || stagingReadRequested) return;
          const since = Date.now() - Math.max(stagingFirstSize || 0, stagingLastRead || 0);
          if (since >= 650) finishSwap(stagingSize);
          else stagingGrace = setTimeout(check, 700 - since);
        };
        stagingGrace = setTimeout(check, 700);
      }
      if (!stagingFirstSize) stagingFirstSize = Date.now();
      return;
    }
    const senderWin = isStaging ? stagingFrame.contentWindow : (frame && frame.contentWindow);

    // Only accept messages from the sandboxed feed frame's own window.
    if (!senderWin || ev.source !== senderWin) {
      if (msg.bridge === 'today') bumpRefused();
      return;
    }

    if (msg.bridge !== 'today' || typeof msg.call !== 'string' || !ALLOWED_CALLS.has(msg.call)) {
      bumpRefused();
      replyTo(senderWin, msg, null, 'refused: call not allowed');
      return;
    }

    if (isStaging && msg.call === 'size') return;
    try {
      switch (msg.call) {
        case 'today.read': {
          await window.todayPages;
          if (streamRecord) {
            if (!isStaging && streamRecord.stats) showStats(streamRecord.stats);
            replyTo(senderWin, msg, stripCoreOwned(streamRecord));
            return;
          }
          const doc = await readJSON('today/data.json');
          if (!isStaging && doc.stats) showStats(doc.stats);
          replyTo(senderWin, msg, stripCoreOwned(doc));
          return;
        }
        case 'view.read': {
          const personal = await readJSON('today/view.json');
          if (!defaultsGroup) {
            replyTo(senderWin, msg, personal);
            return;
          }
          const inherited = await readJSON(encodeURIComponent(defaultsGroup) + '/view.json').catch(function () {
            return {};
          });
          replyTo(senderWin, msg, Object.assign({}, inherited, personal));
          return;
        }
        case 'apps.read': {
          const list = await readJSON('api/apps');
          const names = (list.apps || [])
            .filter(function (a) { return a && a.available && a.status === 'ready'; })
            .map(function (a) { return a.name; });
          replyTo(senderWin, msg, names);
          return;
        }
        case 'clipboard.copy': {
          const active = !!(navigator.userActivation && navigator.userActivation.isActive);
          if (!active) {
            bumpRefused();
            replyTo(senderWin, msg, null, 'refused: clipboard copy requires a click');
            return;
          }
          if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
            await navigator.clipboard.writeText(String(msg.text || ''));
          }
          replyTo(senderWin, msg, { ok: true });
          return;
        }
        case 'size': {
          if (msg.auto && frame.dataset.ownSize === '1') return;
          if (!msg.auto) frame.dataset.ownSize = '1';
          const h = Number(msg.height);
          if (h === 0) {
            await showFallback('Your Brief page needs an update. Showing the standard view for now.');
            return;
          }
          if (Number.isFinite(h) && h > 0) {
            frame.style.height = Math.max(120, Math.min(8000, Math.ceil(h))) + 'px';
          }
          return;
        }
      }
    } catch (err) {
      replyTo(senderWin, msg, null, String(err && err.message || err));
    }
  });

  let lastNeedsDigest = '';

  // The needs list is redrawn only when a need itself changes: moving
  // clocks and gauges in the board payload are not a change.
  function needsDigest(board) {
    const strip = function (v) {
      if (Array.isArray(v)) return v.map(strip);
      if (v && typeof v === 'object') {
        const out = {};
        const CLOCK = { age: 1, age_seconds: 1, elapsed: 1, elapsed_seconds: 1, generated_at: 1, last_seen: 1, updated_at: 1, created_at: 1, started_at: 1, finished_at: 1, expires_at: 1, timestamp: 1, time: 1, gauge: 1 };
        for (const k of Object.keys(v)) {
          if (CLOCK[k]) continue;
          out[k] = strip(v[k]);
        }
        return out;
      }
      return v;
    };
    return JSON.stringify(strip({
      needs_you: (board && board.needs_you) || [],
      can_answer: !!(board && board.can_answer),
    }));
  }

  function loadNeeds() {
    if (!needsEl || !window.bashyBoard || typeof window.bashyBoard.renderNeeds !== 'function') return;
    readJSON('api/sprint')
      .then(function (board) {
        const digest = needsDigest(board);
        if (digest === lastNeedsDigest) return;
        lastNeedsDigest = digest;
        window.bashyBoard.renderNeeds(board, needsEl, loadNeeds, { plain: true });
      })
      .catch(function () {});
  }

  // Counts are not content: the status line moves on its own, so the digest
  // that decides whether the feed frame changes leaves stats out.
  function recordDigest(doc) {
    if (!doc || typeof doc !== 'object') return JSON.stringify(doc);
    const stable = Object.assign({}, doc);
    delete stable.generated_at;
    delete stable.last_seen;
    delete stable.stats;
    return JSON.stringify(stable);
  }

  let streamLive = false;
  let streamRecord = null;
  let streamSource = null;
  let streamRetry = null;
  let stagingFrame = null;
  let stagingTimer = null;
  let stagingGrace = null;
  let stagingReadRequested = false;
  let stagingLastRead = 0;
  let stagingFirstSize = 0;
  let stagingSize = 0;
  let pendingDoc = null;

  const updateBtn = document.createElement('button');
  updateBtn.type = 'button';
  updateBtn.id = 'today-feed-update';
  updateBtn.textContent = 'New items, show';
  updateBtn.hidden = true;
  if (frame && frame.parentNode) frame.parentNode.insertBefore(updateBtn, frame);
  updateBtn.addEventListener('click', function () {
    updateBtn.hidden = true;
    if (pendingDoc) {
      const doc = pendingDoc;
      pendingDoc = null;
      stageSwap(doc, true);
    }
  });

  function frameHasFocus() {
    return !!frame && document.activeElement === frame;
  }

  function clearStaging() {
    if (stagingTimer) { clearTimeout(stagingTimer); stagingTimer = null; }
    if (stagingGrace) { clearTimeout(stagingGrace); stagingGrace = null; }
    stagingReadRequested = false;
    stagingLastRead = 0;
    stagingFirstSize = 0;
    stagingSize = 0;
    if (stagingFrame) {
      const f = stagingFrame;
      stagingFrame = null;
      if (f.parentNode) f.parentNode.removeChild(f);
    }
  }

  // New content is prepared out of sight in a second frame with the same
  // sandbox and only shown once that frame reports itself ready. If it is
  // not ready in 5 seconds the old frame stays.
  async function stageSwap(doc, force) {
    if (!frame) return;
    if (!force && frameHasFocus()) {
      pendingDoc = doc;
      updateBtn.hidden = false;
      return;
    }
    // Fetch the feed again: a page rendered on the server may itself have
    // changed, so the first HTML is never reused for new content.
    try {
      const res = await fetch('today/feed', { cache: 'no-store', credentials: 'same-origin' });
      if (res.ok) {
        feedHTML = await res.text();
        defaultsGroup = (res.headers.get('X-Today-Defaults') || '').trim() || defaultsGroup;
      }
    } catch (e) {}
    if (!feedHTML) return;
    clearStaging();
    const f = document.createElement('iframe');
    f.setAttribute('sandbox', frame.getAttribute('sandbox') || '');
    f.setAttribute('referrerpolicy', 'no-referrer');
    f.title = frame.title || '';
    f.className = frame.className || '';
    // Laid out at the visible frame's width but out of sight and inert, so
    // the page inside can measure itself and report a real size.
    const w = frame.clientWidth || frame.offsetWidth || 600;
    f.style.cssText = 'position:absolute;left:-10000px;top:0;width:' + w + 'px;visibility:hidden;';
    f.setAttribute('aria-hidden', 'true');
    f.setAttribute('tabindex', '-1');
    try { f.inert = true; } catch (e) {}
    f.dataset.staging = '1';
    frame.parentNode.insertBefore(f, frame);
    stagingFrame = f;
    stagingTimer = setTimeout(function () {
      // Not ready in time: keep the change pending and offer it, never
      // drop it just because the digest already moved on.
      clearStaging();
      pendingDoc = doc;
      updateBtn.hidden = false;
    }, Number(window.todayStagingTimeoutMs) || 5000);
    f.srcdoc = feedHTML;
  }

  function finishSwap(height) {
    if (!stagingFrame || !frame) return;
    clearTimeout(stagingTimer);
    stagingTimer = null;
    const y = window.scrollY;
    const pane = frame.parentNode;
    const top = pane ? pane.scrollTop : 0;
    const old = frame;
    const f = stagingFrame;
    stagingFrame = null;
    f.id = 'today-feed-frame';
    f.title = old.title || f.title || '';
    f.className = old.className || '';
    if (old.getAttribute('aria-label')) f.setAttribute('aria-label', old.getAttribute('aria-label'));
    f.style.cssText = '';
    f.removeAttribute('aria-hidden');
    f.removeAttribute('tabindex');
    try { f.inert = false; } catch (e) {}
    pendingDoc = null;
    updateBtn.hidden = true;
    f.dataset.loaded = '1';
    f.dataset.bridgeRefused = old.dataset.bridgeRefused || '0';
    f.hidden = false;
    delete f.dataset.staging;
    if (Number.isFinite(height) && height > 0) {
      f.style.height = Math.max(120, Math.min(8000, Math.ceil(height))) + 'px';
    }
    if (old.parentNode) old.parentNode.removeChild(old);
    frame = f;
    window.scrollTo(0, y);
    if (pane) pane.scrollTop = top;
  }

  function applyRecord(doc) {
    streamRecord = doc;
    showStats(doc.stats);
    const digest = recordDigest(doc);
    if (lastRecordDigest && digest !== lastRecordDigest) {
      if (fallbackShown) renderFallbackDoc(doc);
      else stageSwap(doc);
    }
    lastRecordDigest = digest;
  }

  function loadStatus(refreshFrameOnChange) {
    readJSON('today/data.json')
      .then(function (doc) {
        if (refreshFrameOnChange) applyRecord(doc);
        else {
          showStats(doc.stats);
          lastRecordDigest = recordDigest(doc);
        }
      })
      .catch(function () {
        if (statusEl && statusEl.classList.contains('pulse-waiting')) showStats('');
      });
  }

  function closeStream() {
    if (streamRetry) { clearTimeout(streamRetry); streamRetry = null; }
    if (streamSource) {
      const s = streamSource;
      streamSource = null;
      try { s.close(); } catch (e) {}
    }
    streamLive = false;
  }

  function openStream() {
    if (streamSource || document.hidden) return;
    let src;
    try {
      src = new EventSource('today/stream');
    } catch (e) {
      return;
    }
    streamSource = src;
    src.onmessage = function (ev) {
      let msg;
      try { msg = JSON.parse(ev.data); } catch (e) { return; }
      streamLive = true;
      if (msg.type === 'status') {
        showStats(msg.stats);
        if (streamRecord) streamRecord = Object.assign({}, streamRecord, { stats: msg.stats });
      } else if (msg.type === 'record' && msg.record) {
        streamRecord = msg.record;
        applyRecord(msg.record);
      }
    };
    src.onerror = function () {
      // A dropped or ended stream reconnects; polling covers the gap.
      closeStream();
      streamRetry = setTimeout(openStream, 5000);
    };
  }

  document.addEventListener('visibilitychange', function () {
    if (document.hidden) closeStream();
    else { openStream(); loadNeeds(); }
  });

  async function loadFeed() {
    if (!frame) return;
    try {
      const res = await fetch('today/feed', { cache: 'no-store', credentials: 'same-origin' });
      if (!res.ok) {
        await showFallback('Could not load your Brief page. Showing the standard view for now.');
        frame.dataset.loaded = '1';
        return;
      }
      defaultsGroup = (res.headers.get('X-Today-Defaults') || '').trim();
      feedHTML = await res.text();
      frame.srcdoc = feedHTML;
      frame.dataset.loaded = '1';
    } catch (e) {
      await showFallback('Could not load your Brief page. Showing the standard view for now.');
      frame.dataset.loaded = '1';
    }
  }

  window.todayRefresh = function () { loadStatus(true); };
  window.todayLoadNeeds = loadNeeds;

  loadNeeds();
  loadStatus(false);
  loadFeed();
  openStream();

  // Polling is only the fallback while no stream is live.
  setInterval(function () {
    if (document.hidden) return;
    loadNeeds();
    if (!streamLive) loadStatus(true);
  }, REFRESH_MS);
})();
