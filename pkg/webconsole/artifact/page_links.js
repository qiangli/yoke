// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

// What the content pages share with the Apps page: its background, and the app
// links in the header.

// The background chosen on the Apps page (app.js applyChrome) is behind these
// pages too. A page held beside the chat has none: the page around it does.
(() => {
  if (window.top !== window) return;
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
