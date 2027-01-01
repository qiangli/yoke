// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

// What the pages share: the Apps page's background, the app links in the header,
// and the top bar with Needs you and the stats.

// Needs you and the stats, shown or not: each tab keeps its own choice, from page
// to page and after a reload. A new tab starts with the last choice made anywhere.
window.bashyLook = (() => {
  const KEY = 'bashy.look', SAVED = 'bashy.apps.config';
  const parse = (store, key) => { try { return JSON.parse(window[store].getItem(key)) || {}; } catch { return {}; } };
  function read() {
    const own = parse('sessionStorage', KEY);
    if ('showNeeds' in own) return own;
    const saved = parse('localStorage', SAVED);
    return keep({showNeeds: saved.showNeeds !== false, showStats: saved.showStats !== false});
  }
  function keep(look) {
    try { sessionStorage.setItem(KEY, JSON.stringify(look)); } catch {}
    return look;
  }
  function set(name, on) {
    keep({...read(), [name]: on});
    // Read again before the write: another tab may have changed the settings.
    try { localStorage.setItem(SAVED, JSON.stringify({v: 2, ...parse('localStorage', SAVED), [name]: on})); } catch {} // app.js CFG_VERSION
  }
  return {KEY, read, set};
})();

// The background chosen on the Apps page (app.js applyChrome) is behind these
// pages too. A page held beside the chat has none: the page around it does.
(() => {
  if (window.top !== window || document.getElementById('bg')) return; // Apps paints its own
  const KEY = 'bashy.apps.config', back = document.createElement('div');
  back.id = 'bg';
  document.body.prepend(back);
  const paint = () => {
    let cfg = {};
    try { cfg = JSON.parse(localStorage.getItem(KEY)) || {}; } catch {}
    // app.js: "sky" is the default, and a setting older than version 2 is not used.
    const bg = cfg.v >= 2 && cfg.background || 'sky';
    back.dataset.bashyBg = bg;
    document.body.classList.toggle('has-bg', bg !== 'none');
  };
  window.addEventListener('storage', e => { if (e.key === KEY) paint(); });
  window.addEventListener('pageshow', e => { if (e.persisted) paint(); });
  paint();
})();

// The app links, one part for every page that has them: the starred apps, then
// Today, Sprint and Team, as many as fit, then "…" for all. The stars and the
// recent apps are the Apps page's own lists (app.js), so a star set there or
// here is the same star. The server writes only apps this visitor may open;
// without this script its three links stay as they are.
(() => {
  const nav = document.querySelector('.page-links');
  const more = nav?.querySelector('.page-more');
  if (!more) return;
  const KEY = 'bashy.apps.config';
  const menu = more.querySelector('.page-menu');
  const rows = [...menu.querySelectorAll('a')];
  const known = new Map(rows.map(a => [a.dataset.app, a]));
  const usual = [...nav.children].filter(a => a.dataset.app).map(a => a.dataset.app);

  function load() {
    try {
      const v = JSON.parse(localStorage.getItem(KEY));
      if (v && typeof v === 'object') return v;
    } catch {}
    return {v: 2}; // app.js CFG_VERSION
  }
  const list = (cfg, name) => (Array.isArray(cfg[name]) ? cfg[name] : []).filter(n => known.has(n));
  // Read again before each write: another tab may have changed the settings.
  function change(name, make) {
    const cfg = load();
    cfg[name] = make(Array.isArray(cfg[name]) ? cfg[name] : []);
    try { localStorage.setItem(KEY, JSON.stringify(cfg)); } catch {}
  }
  const links = () => [...nav.children].filter(a => a.dataset.app);
  const shown = () => links().map(a => a.dataset.app);

  // At least one link stays, however narrow the header is.
  function drawLinks() {
    for (const a of links()) a.remove();
    for (const name of new Set([...list(load(), 'favorites'), ...usual])) more.before(known.get(name).cloneNode(true));
    const gap = parseFloat(getComputedStyle(nav).columnGap) || 0;
    const need = () => [...nav.children].reduce((sum, c) => sum + (c.className === 'hint' && c.offsetWidth ? 128 : c.getBoundingClientRect().width) + gap, -gap);
    for (let all = links(); all.length > 1 && need() > nav.clientWidth; ) all.pop().remove();
    place();
  }
  // The list hangs under "…", moved as far as the window needs, also when the
  // links before it change while it is open.
  function place() {
    const at = more.getBoundingClientRect().left, room = document.documentElement.clientWidth - 16;
    const wide = Math.min(240, room - 16);
    menu.style.width = wide + 'px';
    menu.style.left = Math.max(16, Math.min(at, room - wide)) - at + 'px';
  }
  function heading(text) {
    const h = document.createElement('h2');
    h.textContent = text;
    return h;
  }
  function row(name) {
    const div = document.createElement('div');
    div.className = 'page-row';
    const star = document.createElement('button');
    star.type = 'button';
    const paint = () => {
      const on = list(load(), 'favorites').includes(name);
      star.textContent = on ? '★' : '☆';
      star.setAttribute('aria-pressed', String(on));
    };
    star.setAttribute('aria-label', 'Star ' + known.get(name).textContent);
    star.title = 'Starred apps come first in the header';
    star.onclick = () => {
      change('favorites', l => l.includes(name) ? l.filter(n => n !== name) : [...l, name]);
      paint();
      drawLinks();
    };
    paint();
    div.append(known.get(name), star);
    return div;
  }
  // Drawn just before it opens, so no row moves under the pointer.
  function drawMenu() {
    const cfg = load(), top = shown();
    const recent = list(cfg, 'recents').filter(n => !top.includes(n)).slice(0, 3);
    const stars = list(cfg, 'favorites');
    const rest = [...known.keys()].filter(n => !recent.includes(n) && !stars.includes(n));
    menu.replaceChildren(
      ...(recent.length ? [heading('Recent'), ...recent.map(row)] : []),
      heading('All apps'),
      ...stars.filter(n => !recent.includes(n)).map(row), ...rest.map(row));
  }

  more.firstElementChild.addEventListener('click', () => {
    if (more.open) return;
    drawMenu();
    place();
  });
  document.addEventListener('click', e => { if (more.open && !more.contains(e.target)) more.open = false; });
  // A click in an app beside the chat does not reach this document.
  window.addEventListener('blur', () => { more.open = false; });
  more.addEventListener('keydown', e => {
    if (e.key !== 'Escape' || !more.open) return;
    more.open = false;
    more.firstElementChild.focus();
  });
  nav.addEventListener('click', e => {
    const name = e.target.closest('a')?.dataset.app;
    if (!name) return;
    change('recents', l => [name, ...l.filter(n => n !== name)].slice(0, 24));
    more.open = false;
  });
  let width = 0;
  new ResizeObserver(() => {
    if (nav.clientWidth !== width) { width = nav.clientWidth; drawLinks(); }
  }).observe(nav);
  drawLinks();
})();

// The top bar. Two settings on the Apps page say whether Needs you and the stats
// are shown; the settings icon has the same two. A request is never out of sight: with Needs you hidden, a bell with
// the count stands in the header while something waits, and opens the list.
document.addEventListener('DOMContentLoaded', () => {
  const get = id => document.getElementById(id);
  const bell = get('needs-btn'), box = get('top-needs'), stats = get('top-stats');
  const framed = window.top !== window;
  if (framed) { stats?.remove(); get('top-strip')?.remove(); } // the page around it has the bar
  let open = 0, failed = 0;
  function paint() {
    const look = bashyLook.read(), noNeeds = !look.showNeeds;
    document.body.classList.toggle('no-needs', noNeeds || framed);
    document.body.classList.toggle('no-stats', !look.showStats);
    for (const c of checks) c.checked = look[c.dataset.look];
    if (bell) {
      const lost = failed > 1; // one missed reading is a restart, not news
      bell.hidden = framed || !lost && !(open && noNeeds);
      bell.querySelector('b').textContent = lost ? '!' : open > 99 ? '99+' : open || '';
      bell.title = lost ? 'What waits for you cannot be read now' : open === 1 ? '1 request waits for you' : open + ' requests wait for you';
      bell.setAttribute('aria-label', bell.title);
    }
  }
  // The settings icon: the same settings as on the Apps page.
  const look = get('look-menu'), checks = [...look?.querySelectorAll('[data-look]') || []];
  for (const c of checks) c.onchange = () => {
    bashyLook.set(c.dataset.look, c.checked);
    all();
  };
  const closeLook = () => { if (look) look.open = false; };
  document.addEventListener('click', e => { if (!look?.contains(e.target)) closeLook(); });
  window.addEventListener('blur', closeLook);
  look?.addEventListener('keydown', e => {
    if (e.key !== 'Escape' || !look.open) return;
    closeLook();
    look.firstElementChild.focus();
  });
  // Apps keeps the launcher mounted. Load the shared chat only on first use.
  const launcherChat = get('app') && get('today-chat-slot');
  if (launcherChat) {
    const show = get('chat-btn');
    const scripts = ['dashboard.js', 'vendor/xterm.js', 'term.js', 'vendor/markdown-it.js', 'today_chat.js'];
    show.onclick = async () => {
      show.disabled = true;
      if (!document.querySelector('link[href="vendor/xterm.css"]')) {
        document.head.append(Object.assign(document.createElement('link'), {rel: 'stylesheet', href: 'vendor/xterm.css'}));
      }
      launcherChat.hidden = false;
      launcherChat.textContent = 'Loading chat…';
      launcherChat.scrollIntoView({block: 'end'});
      try {
        while (scripts.length) {
          await new Promise((resolve, reject) => {
            const script = document.createElement('script');
            script.src = scripts[0];
            script.onload = resolve;
            script.onerror = reject;
            document.head.append(script);
          });
          scripts.shift();
        }
      } catch {
        launcherChat.textContent = 'Could not load chat. Select Chat to try again.';
      } finally {
        show.disabled = false;
      }
    };
  }
  // Sprint and Team open beside the chat on Today.
  if (!get('today-chat-slot')) get('chat-btn')?.addEventListener('click', () => {
    const here = document.querySelector('.page-links a[aria-current][data-beside]');
    try {
      sessionStorage.setItem('today.chat', 'open');
      if (here) sessionStorage.setItem('today.beside', here.pathname);
      else sessionStorage.removeItem('today.beside');
    } catch {}
  });
  async function read(path) {
    const res = await fetch(path, {cache: 'no-store', credentials: 'same-origin'});
    if (!res.ok) throw new Error('HTTP ' + res.status);
    return res.json();
  }
  // A reading that fails keeps the last one; the next one tries again.
  async function readNeeds() {
    if (framed || document.hidden || !bell) return;
    try {
      const needs = await read('api/sprint/needs');
      open = needs.approvals || 0;
      failed = 0;
      if (box) box.needs = needs;
    } catch { failed++; }
    paint();
  }
  async function readStats() {
    if (framed || document.hidden || !stats || document.body.classList.contains('no-stats')) return;
    try { stats.show((await read('today/data.json')).stats); } catch {}
  }
  const all = () => { paint(); readNeeds(); readStats(); };
  if (stats && bell) stats.links = {agent: 'sprint/', sprint: 'sprint/', todo: 'sprint/', 'quota left': 'sprint/#quota', decision: 'sprint/#needs'};
  box?.addEventListener('bashy-plan', () => { location.href = bell.href; });
  // The tab's own storage: a page held beside the chat follows the one around it.
  window.addEventListener('storage', e => { if (e.key === bashyLook.KEY) all(); });
  window.addEventListener('bashy-look', all); // Settings, on this same page
  window.addEventListener('pageshow', e => { if (e.persisted) all(); });
  document.addEventListener('visibilitychange', all);
  document.addEventListener('bashy-panes', all); // Today opened or closed a pane
  setInterval(readNeeds, 15000);
  setInterval(readStats, 60000);
  all();
});
