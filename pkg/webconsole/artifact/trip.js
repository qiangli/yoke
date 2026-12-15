// Trip readings and expandable warning lights in the Steward window.
(() => {
  if (customElements.get('bashy-trip')) return;
  customElements.define('bashy-trip', class extends HTMLElement {
    connectedCallback() {
      this.innerHTML = `
        <style>
          bashy-trip { display:flex; align-items:center; flex-wrap:wrap; gap:.45rem 1rem; font-size:.82rem; line-height:1.45; color:var(--foreground) }
          bashy-trip strong { font-variant-numeric:tabular-nums }
          bashy-trip code { display:block; font-size:.7rem; color:var(--muted-foreground); overflow-wrap:anywhere }
          bashy-trip ul { margin:.4rem 0; padding-left:1.1rem; overflow-wrap:anywhere }
        </style>
        <strong>Trip</strong>
        <span><strong class="trip-count">—</strong> closed today<code>bashy todo list --all</code></span>
        <span>Model cost <strong class="trip-cost">—</strong><code>bashy otel cost</code></span>
        <code class="trip-missing"></code>
        <div data-gauge-detail="needs" hidden>
          <section class="bd-needs" aria-label="Needs you"></section>
        </div>`;
      for (const panel of ['steward','runs','trip']) {
        const list = document.createElement('ul');
        list.dataset.gaugeDetail = panel;
        list.hidden = true;
        this.append(list);
      }
      this.unsubscribe = window.bashyBoard.subscribe(board => {
        const row = window.bashyBoard.rows(board,'steward')[0];
        let duties = [];
        try { duties = JSON.parse(row?.duties || '[]') || []; } catch {}
        this.updateDetail('steward', duties.filter(d => d.exit_status || d.timed_out)
          .map(d => d.name+' · '+(d.timed_out ? 'timed out' : 'exit '+d.exit_status)));
        window.bashyBoard.renderNeeds(board, this.querySelector('.bd-needs'));
        this.updateDetail('runs', (board.runs || []).filter(run => run.stale || run.blocked || run.state === 'blocked')
          .map(run => '#'+run.id+' '+run.label+' · '+(run.stale ? 'stale' : 'blocked')));
      });
      this.refresh();
      this.timer = setInterval(() => this.refresh(), 60000);
    }

    disconnectedCallback() {
      clearInterval(this.timer);
      this.unsubscribe?.();
    }

    updateDetail(panel, items) {
      const list = this.querySelector('[data-gauge-detail="'+panel+'"]');
      list.replaceChildren(...items.map(text => {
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
      this.updateDetail('trip',trip.failed || []);
    }
  });
})();
