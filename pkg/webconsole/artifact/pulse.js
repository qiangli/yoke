// The dashboard strip of Today, for this computer and for the cloud page.
// It draws the record's one status text, "1 agent live · cpu 42%", and knows
// only its shapes: a count, a share ("4 of 5 machines online") and a
// percentage. A new entry in that text gets a tile with no change here. The
// text may come from another computer, so it is only ever set as text, and
// links come only from the page that owns this element.
(() => {
  if (customElements.get('bashy-pulse')) return;

  const style = `
    bashy-pulse {
      --p-ink:var(--foreground,var(--ink)); --p-soft:var(--muted-foreground,var(--muted));
      --p-line:var(--border,var(--line)); --p-tint:var(--primary,var(--accent)); --p-warn:var(--warn,#b45309);
      display:flex; flex-wrap:wrap; gap:1px; overflow:hidden; min-width:0;
      background:var(--p-line); border:1px solid var(--p-line); border-radius:14px;
      color:var(--p-ink); line-height:1.25; font-variant-numeric:tabular-nums;
      box-shadow:0 1px 2px #0000000d;
    }
    bashy-pulse:empty { display:none; }
    bashy-pulse.pulse-waiting .pulse-tile > * { visibility:hidden; }
    bashy-pulse .pulse-unknown b { color:var(--p-soft); font-weight:500; }
    bashy-pulse .pulse-tile {
      flex:1 1 7.25rem; min-width:0; box-sizing:border-box; display:flex; flex-direction:column; gap:.15rem;
      padding:.7rem 1rem .75rem; background:var(--card); color:inherit; text-decoration:none; overflow-wrap:anywhere;
    }
    bashy-pulse a.pulse-tile:hover { background:color-mix(in srgb,var(--p-tint) 8%,var(--card)); }
    bashy-pulse a.pulse-tile:focus-visible { outline:2px solid var(--p-tint); outline-offset:-3px; border-radius:12px; }
    bashy-pulse b { font-size:1.45rem; font-weight:650; letter-spacing:-.02em; line-height:1.15; }
    bashy-pulse small { font-size:.85rem; font-weight:500; letter-spacing:0; color:var(--p-soft); }
    bashy-pulse .pulse-name { font-size:.8rem; color:var(--p-soft); }
    bashy-pulse .pulse-percent .pulse-name { order:1; }
    /* Only the first letter, as the row writes its names: "Quota left", "Mem high". */
    bashy-pulse .pulse-percent .pulse-name::first-letter { text-transform:uppercase; }
    bashy-pulse .pulse-percent[data-name=cpu] .pulse-name { text-transform:uppercase; }
    bashy-pulse .pulse-meter {
      order:2; height:4px; margin-top:.3rem; border-radius:4px; overflow:hidden;
      background:color-mix(in srgb,var(--p-tint) 18%,var(--card));
    }
    bashy-pulse .pulse-meter i { display:block; height:100%; border-radius:4px; background:var(--p-tint); transition:width .4s; }
    bashy-pulse [data-level=high] .pulse-meter { background:color-mix(in srgb,var(--p-warn) 20%,var(--card)); }
    bashy-pulse [data-level=high] .pulse-meter i { background:var(--p-warn); }
    bashy-pulse .pulse-high { color:var(--p-warn); font-weight:600; }
    @media (max-width:600px) {
      bashy-pulse .pulse-tile { flex-basis:calc(33.333% - 1px); padding:.55rem .5rem .6rem; }
      bashy-pulse b { font-size:1.2rem; }
      bashy-pulse .pulse-name { font-size:.75rem; }
    }
    @media (prefers-reduced-motion:reduce) { bashy-pulse .pulse-meter i { transition:none; } }
  `;
  const HIGH = 90;

  function el(tag, cls, text) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  }

  // The words stay in reading order, so a screen reader and a copy of the
  // strip give the same line the terminal prints.
  function tile(part, links) {
    let m, box;
    const count = /^(\d+)( of \d+)? (.+)$/.exec(part);
    if (count) {
      const word = count[3].split(' ')[0].toLowerCase().replace(/s$/, '');
      const href = Object.hasOwn(links, word) ? links[word] : '';
      box = el(href ? 'a' : 'span', 'pulse-tile');
      box.dataset.word = word;
      if (href) box.href = href;
      const figure = el('b', '', count[1]);
      if (count[2]) figure.append(el('small', '', count[2]));
      box.append(figure, ' ', el('span', 'pulse-name', count[3]));
    } else if ((m = /^(.+) (\d{1,3}(?:\.\d)?)%$/.exec(part))) {
      const used = Math.min(100, +m[2]);
      const word = m[1].toLowerCase();
      const href = Object.hasOwn(links, word) ? links[word] : '';
      box = el(href ? 'a' : 'span', 'pulse-tile pulse-percent');
      if (href) box.href = href;
      box.dataset.name = box.dataset.word = word;
      const name = el('span', 'pulse-name', m[1]);
      box.append(name, ' ', el('b', '', m[2] + '%'));
      if (word !== 'quota left' && used >= HIGH) {
        box.dataset.level = 'high';
        name.append(el('span', 'pulse-high', ' high'));
      }
      const meter = el('span', 'pulse-meter'), fill = el('i');
      meter.setAttribute('aria-hidden', 'true');
      fill.style.width = used + '%';
      meter.append(fill);
      box.append(meter);
    } else box = el('span', 'pulse-tile', part);
    return box;
  }

  class BashyPulse extends HTMLElement {
    #text = '';
    #links = {};
    #waiting = true;
    connectedCallback() {
      // A server-drawn page puts the text in the element or its attribute.
      const text = this.getAttribute('text') || this.textContent;
      if (!this.#waiting) return;
      if (text) this.show(text);
      // Unseen tiles of the usual line keep its place at every width, so the
      // page below does not move when the readings arrive.
      else this.#draw();
    }
    show(text) {
      text = String(text || '').trim();
      if (text === this.#text && !this.#waiting) return;
      this.#text = text;
      this.#waiting = false;
      this.#draw();
    }
    // Links use the singular noun for counts and the full label for percentages.
    set links(links) {
      this.#links = links || {};
      this.#draw();
    }
    set pageCounts(counts) {
      this.counts = counts;
      this.#draw();
    }
    #draw() {
      const focused = this.contains(document.activeElement) ? document.activeElement.dataset.word : '';
      const draw = (text, links) => text.split(' · ').filter(Boolean).map(part => tile(part, links));
      const usual = draw(this.getAttribute('placeholder') || '', this.#waiting ? {} : this.#links);
      this.classList.toggle('pulse-waiting', this.#waiting);
      let text = this.#text;
      if (this.counts) {
        const {agents, doing} = this.counts;
        text = text.replace(/\d+ agents? live/, agents + (agents === 1 ? ' agent live' : ' agents live'))
          .replace(/\d+ sprints? running/, doing + (doing === 1 ? ' sprint in Doing' : ' sprints in Doing'));
      }
      const tiles = this.#waiting ? usual : draw(text, this.#links);
      // A usual reading that is not known yet keeps its place, as a dash. A
      // click on the page below lands where it was aimed.
      if (!this.#waiting && tiles.length) usual.forEach((t, i) => {
        if (tiles.some(known => known.dataset.word === t.dataset.word)) return;
        t.classList.add('pulse-unknown');
        t.querySelector('b').textContent = '–';
        tiles.splice(i, 0, t);
      });
      this.replaceChildren(...tiles.flatMap((t, i) => i ? [' ', t] : [t]));
      if (focused) tiles.find(t => t.dataset.word === focused)?.focus();
    }
  }
  document.head.append(el('style', '', style));
  customElements.define('bashy-pulse', BashyPulse);
})();
