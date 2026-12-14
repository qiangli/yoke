// Trip readings and expandable warning lights in the Steward window.
(() => {
  if (customElements.get('bashy-trip')) return;
  const lights = {
    owner: ['Waiting for you','bashy approve allow|deny ID'],
    failed: ['Failed commands · last hour','bashy otel failed'],
    duties: ['Failed duties','bashy steward duties --json'],
    runs: ['Blocked or stale runs','bashy weave doctor'],
  };
  customElements.define('bashy-trip', class extends HTMLElement {
    connectedCallback() {
      this.innerHTML = `
        <style>
          bashy-trip { display:flex; align-items:center; flex-wrap:wrap; gap:.45rem 1rem; font-size:.82rem; line-height:1.45; color:var(--foreground) }
          bashy-trip strong { font-variant-numeric:tabular-nums }
          bashy-trip code { display:block; font-size:.7rem; color:var(--muted-foreground); overflow-wrap:anywhere }
          bashy-trip details { background:var(--card); border:1px solid var(--border); border-radius:.65rem; max-width:100%; padding:.4rem .7rem }
          bashy-trip summary { cursor:pointer; font-weight:600; color:var(--warn,var(--primary)) }
          bashy-trip summary::before { content:"● " }
          bashy-trip ul { margin:.4rem 0; padding-left:1.1rem; overflow-wrap:anywhere }
        </style>
        <strong>Trip</strong>
        <span><strong class="trip-count">—</strong> closed today<code>bashy todo list --all</code></span>
        <span>Model cost <strong class="trip-cost">—</strong><code>bashy otel cost</code></span>
        <code class="trip-missing"></code>`;
      for (const [id,[label,command]] of Object.entries(lights)) {
        const light = document.createElement('details');
        light.dataset.light = id;
        light.hidden = true;
        light.innerHTML = '<summary><span></span><code></code></summary><ul></ul>';
        light.querySelector('span').textContent = label;
        light.querySelector('code').textContent = command;
        this.append(light);
      }
      this.unsubscribe = window.bashyBoard.subscribe(board => {
        const row = window.bashyBoard.rows(board,'steward')[0];
        let duties = [];
        try { duties = JSON.parse(row?.duties || '[]') || []; } catch {}
        this.updateLight('duties', duties.filter(d => d.exit_status || d.timed_out)
          .map(d => d.name+' · '+(d.timed_out ? 'timed out' : 'exit '+d.exit_status)));
        this.updateLight('owner', (board.needs_you || []).map(n =>
          n.title+' · '+n.answer+' · bashy approve deny '+(n.short || n.id)));
        this.updateLight('runs', (board.runs || []).filter(run => run.stale || run.blocked || run.state === 'blocked')
          .map(run => '#'+run.id+' '+run.label+' · '+(run.stale ? 'stale' : 'blocked')));
      });
      this.refresh();
      this.timer = setInterval(() => this.refresh(), 60000);
    }

    disconnectedCallback() {
      clearInterval(this.timer);
      this.unsubscribe?.();
    }

    updateLight(id, items) {
      const light = this.querySelector('[data-light="'+id+'"]');
      light.hidden = !items.length;
      light.querySelector('span').textContent = lights[id][0]+' ('+items.length+')';
      light.querySelector('ul').replaceChildren(...items.map(text => {
        const li = document.createElement('li');
        li.textContent = text;
        return li;
      }));
    }

    async refresh() {
      let trip = {};
      try {
        const response = await fetch(new URL('api/steward/trip',document.baseURI));
        if (response.ok) trip = await response.json();
      } catch {}
      this.querySelector('.trip-count').textContent = trip.closed_today ?? '—';
      this.querySelector('.trip-cost').textContent = trip.cost_usd == null ? 'unavailable' :
        (trip.estimated ? '≈ ' : '')+trip.cost_usd.toLocaleString(undefined,{style:'currency',currency:'USD'});
      this.querySelector('.trip-missing').textContent = trip.failed == null ? 'Failures unavailable · bashy otel failed' : '';
      this.updateLight('failed',trip.failed || []);
    }
  });
})();
