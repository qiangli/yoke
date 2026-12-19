// Read-only instruments shared by the Steward window, sprint board and Today.
(() => {
  if (customElements.get('bashy-stats')) return;

  const style = `
    bashy-stats {
      display:block; container-type:inline-size; min-width:0; color:var(--foreground);
      font-size:.8rem; line-height:1.4; font-variant-numeric:tabular-nums;
      --instrument-warn:var(--warn, color-mix(in srgb, orange 70%, var(--foreground)));
    }
    bashy-stats [hidden] { display:none; }
    bashy-stats .instruments {
      display:grid; grid-template-columns:repeat(5,minmax(0,1fr)); gap:1px;
      border:1px solid var(--border); background:var(--border); border-radius:.85rem; overflow:hidden;
    }
    bashy-gauge { color:var(--primary); font-variant-numeric:tabular-nums; }
    bashy-gauge[data-level=warning], bashy-gauge[data-level=alert] { color:var(--warn, darkorange); }
    bashy-gauge button {
      font:inherit; color:inherit; cursor:pointer; border:none; background:var(--card); overflow-wrap:anywhere;
    }
    bashy-gauge button:focus-visible { outline:2px solid currentColor; outline-offset:-2px; }
    bashy-gauge .dial {
      width:100%; height:100%; padding:.75rem .35rem; text-align:center;
      display:flex; flex-direction:column; align-items:center;
    }
    bashy-gauge .dial strong, bashy-stats th {
      font-weight:650; font-size:.68rem; color:var(--muted-foreground); text-transform:uppercase; letter-spacing:.06em;
    }
    bashy-gauge .icon { display:inline-block; vertical-align:middle; margin-right:.35em; }
    bashy-gauge svg[data-gauge] { display:block; width:min(100%,8rem); height:auto; margin:.2rem 0; }
    bashy-stats[compact] svg[data-gauge] { width:min(100%,6.3rem); }
    bashy-gauge b { display:block; font-size:1.7rem; margin-block:auto; }
    bashy-gauge span { font-weight:600; font-size:.75rem; color:var(--foreground); }
    bashy-gauge [data-light] { border:1px solid currentColor; border-radius:8px; padding:3px 8px; margin:.2rem; }
    bashy-gauge code { display:block; }
    bashy-stats code { font-size:.68rem; font-weight:400; color:var(--muted-foreground); overflow-wrap:anywhere; }
    bashy-stats .stats-command { display:block; margin:.28rem .3rem .45rem; }
    bashy-stats details { background:var(--card); border-radius:.65rem; border:1px solid var(--border); margin-top:.45rem; }
    bashy-stats summary { cursor:pointer; font-weight:620; padding:.55rem .8rem; }
    bashy-stats summary:focus-visible { outline:2px solid var(--primary); border-radius:inherit; }
    bashy-stats summary code { margin-inline-start:.8rem; }
    bashy-stats .limited { color:var(--instrument-warn); }
    bashy-stats ul { margin:.1rem .7rem .65rem 1.8rem; padding:0; overflow-wrap:anywhere; }
    bashy-stats .vendor-scroll { overflow-x:auto; }
    bashy-stats table { border-collapse:collapse; width:100%; font-size:.75rem; text-align:left; }
    bashy-stats th, bashy-stats td { border-top:1px solid var(--border); padding:.45rem .7rem; vertical-align:top; }
    bashy-stats td:nth-child(4), bashy-stats td:nth-child(5), bashy-stats th:nth-child(4), bashy-stats th:nth-child(5) { text-align:right; }
    bashy-stats td div { white-space:nowrap; }
    bashy-stats td code { display:block; margin-top:.15rem; }
    bashy-stats tr[data-account]:hover { background:color-mix(in srgb,var(--primary) 5%,var(--card)); }
    @container (max-width: 610px) {
      bashy-stats .instruments { grid-template-columns:repeat(6,minmax(0,1fr)); }
      bashy-stats .instruments bashy-gauge { grid-column:span 2; padding:.5rem .2rem; }
      bashy-stats .instruments bashy-gauge:nth-last-child(-n+2) { grid-column:span 3; }
      bashy-stats svg[data-gauge] { width:min(100%,6.4rem); }
      bashy-stats summary code { display:block; }
    }
  `;

  function el(tag, text) {
    const n = document.createElement(tag);
    if (text != null) n.textContent = text;
    return n;
  }
  function svg(tag, attrs) {
    const n = document.createElementNS('http://www.w3.org/2000/svg', tag);
    for (const [k,v] of Object.entries(attrs)) n.setAttribute(k, v);
    return n;
  }
  const number = x => x == null || String(x).trim() === '' || !Number.isFinite(+x) ? null : +x;
  const percent = n => n == null ? '—' : Math.round(n * 10) / 10 + '%';
  const reset = t => Number.isFinite(Date.parse(t))
    ? new Date(t).toLocaleString(undefined, {month:'short',day:'numeric',hour:'numeric',minute:'2-digit'}) : '—';
  const limited = q => ['rate-limited','throttled','exhausted','cooldown'].includes(q.status);
  // Headroom on the wire is a fraction. Missing or stale measurements are
  // never a zero reading, and inferred usage is not a fresh quota estimate.
  const remaining = q => q.status === 'stale' || String(q.stale) === 'true' ? null : number(q.headroom);
  const headroom = q => remaining(q) == null ? null : remaining(q) * 100;

  // Only the artwork varies by cue. Labels, readings and severity are data.
  const icons = {
    speed: 'M2 18a10 10 0 1 1 20 0H2M12 15l5-7',
    revs: 'M2 18a10 10 0 1 1 20 0H2M12 15L7 9M12 4v3M19 7l-2 2',
    temperature: 'M10 14V5a2 2 0 1 1 4 0v9a4 4 0 1 1-4 0M17 6h4M17 10h3',
    disk: 'M3 14l3-9h12l3 9v5H3zM3 14h18M6 17h2M10 17h2',
    fuel: 'M3 21h13M5 21V3h10v18M5 10h10M15 12h2v4a2 2 0 0 0 4 0V8l-3-3',
    alarm: 'M12 3L2 21h20zM12 9v5M12 17v1',
    review: 'M2 12Q12-4 22 12Q12 28 2 12M9 12a3 3 0 1 0 6 0a3 3 0 1 0-6 0',
    decisions: 'M3 4h18v13H9l-5 4v-4H3zM9 9a3 3 0 1 1 3 3M12 14v1',
    ready: 'M3 12l6 6L21 5',
    'flat-tire': 'M4 19a10 10 0 1 1 16 0H4M8 11a4 4 0 1 0 8 0a4 4 0 1 0-8 0',
    odometer: 'M2 6h20v12H2zM8 6v12M16 6v12M12 10v4'
  };
  function dial({label,value:pct}, text) {
    const dial = svg('svg', {viewBox:'0 0 144 80', role:'img','aria-label':label+' '+text});
    const arc = {d:'M 10 70 A 62 62 0 0 1 134 70', fill:'none', pathLength:100, 'stroke-width':9, 'stroke-linecap':'round'};
    dial.append(svg('path', {...arc,stroke:'var(--border)'}));
    const value = Math.min(100, Math.max(0,pct));
    if (value > 0) dial.append(svg('path', {...arc, stroke:'currentColor', 'stroke-dasharray':value+' 100'}));
    dial.append(svg('path', {d:'M 19 70 A 53 53 0 0 1 125 70', pathLength:100,
      fill:'none', stroke:'var(--muted-foreground)', 'stroke-width':3, 'stroke-dasharray':'0.6 9.4', opacity:.65}));
    const reading = svg('text', {x:72,y:67,fill:'var(--foreground)','text-anchor':'middle','font-size':24,'font-weight':650});
    reading.textContent = text;
    dial.append(reading);
    return dial;
  }

  class BashyGauge extends HTMLElement {
    static light(record) { return record.cue === 'alarm' || record.cue === 'review'; }
    static create(record, open) {
      const part = el('bashy-gauge');
      const {id,cue,label,value,unit,level,text,command} = record;
      part.dataset.level = level;
      const button = el('button');
      button.type = 'button';
      button.title = command || label;
      button.onclick = () => open(record);
      const icon = svg('svg', {class:'icon',viewBox:'0 0 24 24',width:16,height:16,fill:'none',
        stroke:'currentColor','stroke-width':2,'aria-hidden':true});
      icon.append(svg('path',{d:icons[cue]}));
      if (this.light(record)) {
        button.dataset.light = id;
        button.dataset.count = value;
        button.append(icon, [label,value,text].filter(v => v !== '' && v != null).join(' · '), el('code',command));
      } else {
        button.className = 'dial';
        const title = el('strong');
        title.append(icon,label);
        const reading = unit === '%' ? dial(record,percent(value)) : el('b',value ?? '—');
        reading.dataset.gauge = id;
        button.append(title,reading,el('span',text));
      }
      part.append(button);
      return part;
    }
  }
  customElements.define('bashy-gauge',BashyGauge);

  function accountRow(account, windows) {
    const tr = el('tr');
    tr.dataset.account = account;
    const vendor = windows[0].provider || windows[0].label || '—';
    tr.append(el('td',vendor),el('td',windows[0].plan || account));
    if (windows[0].plan && windows[0].plan !== account) tr.cells[1].append(el('div',account));
    // Keep all windows aligned in one account row, most constrained first.
    for (const cell of [q=>q.window, q=>percent(number(q.used_percent)), q=>percent(headroom(q)),
      q=>reset(q.reset_at), q=>q.status === 'ok' && number(q.used_percent)==null ? 'unmeasured' : q.status || 'unmeasured']) {
      const td = el('td');
      for (const q of windows) {
        const line = el('div',cell(q) || '—');
        if (limited(q)) line.className = 'limited';
        td.append(line);
      }
      tr.append(td);
    }
    if (windows.some(q=>remaining(q)==null || limited(q))) {
      const filter = /^[a-z0-9._/-]+$/i.test(account) ? ' --provider '+account : '';
      tr.lastChild.append(el('code','bashy model quota'+filter+' --json'));
    }
    return tr;
  }

  function section(title, command) {
    const block = el('details'), heading = el('summary');
    heading.append(el('span',title),el('code',command));
    block.append(heading);
    return block;
  }
  class BashyStats extends HTMLElement {
    connectedCallback() {
      this.dials = el('div');
      this.dials.className = 'instruments';
      this.dials.append(el('figure','Waiting for readings…'));
      const command = el('code','bashy steward gauges --json');
      command.className = 'stats-command';
      this.lights = el('div');
      this.detail = section('','');
      this.detail.hidden = true;
      this.detail.append(el('ul'));
      this.vendors = section('Vendors','bashy model quota --json');
      this.vendors.dataset.vendors = '';
      this.vendors.dataset.gaugeDetail = 'quota';
      this.vendors.open = !this.hasAttribute('compact');
      const wrap = el('div'), table = el('table'), head = table.createTHead().insertRow();
      wrap.className = 'vendor-scroll';
      for (const label of ['Vendor','Plan / account','Window','Used','Headroom','Reset (local)','Status']) head.append(el('th',label));
      this.body = table.createTBody();
      wrap.append(table);
      this.vendors.append(wrap);
      this.replaceChildren(el('style',style),this.dials,command,this.lights,this.detail,this.vendors);
      this.unsubscribe = window.bashyBoard.subscribe(board => this.update(board));
    }
    disconnectedCallback() { this.unsubscribe?.(); }

    open(record) {
      // Prefer the panel's own interactive view. Simple tables can also
      // be opened directly, without another renderer for every panel.
      const panel = document.querySelector('[data-gauge-detail="'+CSS.escape(record.detail)+'"]');
      if (panel) {
        panel.hidden = false;
        if (panel.matches('details')) panel.open = true;
        panel.scrollIntoView({block:'nearest'});
        return;
      }
      this.selected = record;
      this.showRows();
      this.detail.hidden = false;
      this.detail.open = true;
      this.detail.scrollIntoView({block:'nearest'});
    }

    showRows() {
      const {detail,command} = this.selected;
      const panel = this.board.panels?.find(p => p.id === detail);
      this.detail.querySelector('summary span').textContent = panel?.title || detail;
      this.detail.querySelector('summary code').textContent = command;
      const rows = window.bashyBoard.rows(this.board,detail);
      this.detail.querySelector('ul').replaceChildren(...(rows.length ?
        rows.map(row => el('li',Object.values(row).filter(Boolean).join(' · '))) :
        [el('li',panel?.collapsed || 'No readings')]));
    }

    update(board) {
      this.board = board;
      if (this.selected) this.showRows();
      const dials = [], lights = [];
      for (const record of board.gauges || []) {
        const light = BashyGauge.light(record);
        if (light && (record.level === 'ok' || record.detail === 'work')) continue;
        (light ? lights : dials).push(BashyGauge.create(record, r => this.open(r)));
      }
      this.dials.replaceChildren(...dials);
      this.lights.replaceChildren(...lights);
      const quota = window.bashyBoard.rows(board,'quota');
      const accounts = new Map();
      for (const q of quota) {
        if (String(q.configured)==='false') continue;
        const id = q.account || q.label || q.provider;
        if (!accounts.has(id)) accounts.set(id,[]);
        accounts.get(id).push(q);
      }
      const tightest = (a,b) => (remaining(a) ?? Infinity) - (remaining(b) ?? Infinity);
      const vendors = [];
      for (const [id, windows] of accounts) {
        windows.sort(tightest);
        vendors.push(accountRow(id,windows));
      }
      this.vendors.querySelector('summary span').textContent = 'Vendors · '+accounts.size+(accounts.size === 1 ? ' account' : ' accounts');
      if (!vendors.length) {
        const tr = el('tr'), td = el('td','No account readings available');
        td.colSpan = 7;
        tr.append(td);
        vendors.push(tr);
      }
      this.body.replaceChildren(...vendors);
    }
  }
  customElements.define('bashy-stats',BashyStats);
})();

// bashy-needs: the ONE Needs-you box. A bell, the open-request count, the
// severity as a word AND a colour (never colour alone), and the newest open
// request waiting on the owner ahead of any mixed agenda summary. The list
// itself lives in the planning panel, which the box's one action, "Plan with
// me", asks the page to open (the bubbling `bashy-plan` event). Every string
// is drawn as text, never markup.
(() => {
  if (customElements.get('bashy-needs')) return;
  const style = document.createElement('style');
  style.textContent = `
    bashy-needs { display:flex; flex-wrap:wrap; align-items:center; gap:.5rem .75rem;
      border:1px solid var(--border); border-left:.35rem solid var(--sev); border-radius:.5rem;
      padding:.6rem .8rem; margin:.5rem 0 1rem; background:var(--card); --sev:var(--muted-foreground); }
    bashy-needs[data-severity=red] { --sev:#dc2626; }
    bashy-needs[data-severity=amber] { --sev:var(--warn, darkorange); }
    bashy-needs[data-severity=none] { padding:.3rem .6rem; font-size:.85rem; --sev:var(--ok, green); }
    bashy-needs .bell { width:1.3rem; height:1.3rem; color:var(--sev); flex:none; }
    bashy-needs .count { font-size:1.4rem; font-variant-numeric:tabular-nums; }
    bashy-needs[data-severity=none] .count { font-size:1rem; }
    bashy-needs .sev { font-weight:700; color:var(--sev); text-transform:uppercase; font-size:.72rem; letter-spacing:.05em; }
    bashy-needs .line { flex:1 1 12rem; min-width:0; overflow-wrap:anywhere; }
    bashy-needs .line .more { display:block; font-size:.78rem; color:var(--muted-foreground); margin-top:.1rem; }
    bashy-needs button { padding:.4rem .7rem; border:1px solid var(--primary); border-radius:.45rem;
      color:var(--primary); background:var(--card); cursor:pointer; font:inherit; }
  `;
  document.head.append(style);
  const WORDS = { red: 'urgent', amber: 'waiting', grey: 'low', none: 'clear' };
  const RANK = { none: 0, grey: 1, amber: 2, red: 3 };
  const BELL = 'M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9M13.7 21a2 2 0 0 1-3.4 0';
  const el = (tag, cls, text) => {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  };
  const cleanTitle = s => String(s ?? '').replace(/\s+/g, ' ').trim();
  const createdMs = r => {
    if (!r?.created || String(r.created).startsWith('0001-')) return null;
    const t = Date.parse(r.created);
    return Number.isFinite(t) ? t : null;
  };
  const newestRequest = list => {
    if (!list?.length) return null;
    let best = list[0];
    for (let i = 1; i < list.length; i++) {
      const cur = list[i];
      const bt = createdMs(best), ct = createdMs(cur);
      if (bt != null && ct != null) {
        if (ct >= bt) best = cur;
      } else if (Number.isFinite(best?.age_seconds) && Number.isFinite(cur?.age_seconds)) {
        if (cur.age_seconds <= best.age_seconds) best = cur;
      } else {
        best = cur;
      }
    }
    return best;
  };
  const requestSeverity = r => {
    if (r?.urgency === 'urgent' || r?.urgency === 'high' || r?.state === 'overdue' || r?.state === 'escalated') return 'red';
    if (!r?.kind || r.kind === 'decision' || r.kind === 'approval' || r.kind === 'action') return 'amber';
    return 'grey';
  };
  const worstRequestsSeverity = list => {
    let best = 'none';
    for (const r of list || []) {
      const s = requestSeverity(r);
      if (RANK[s] > RANK[best]) best = s;
    }
    return best;
  };

  class BashyNeeds extends HTMLElement {
    connectedCallback() {
      if (this.built) return;
      this.built = true;
      this.setAttribute('role', 'region');
      this.setAttribute('aria-label', 'Needs you');
      this.setAttribute('aria-live', 'polite');
      const bell = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
      bell.setAttribute('class', 'bell');
      bell.setAttribute('viewBox', '0 0 24 24');
      bell.setAttribute('aria-hidden', 'true');
      bell.setAttribute('fill', 'none');
      bell.setAttribute('stroke', 'currentColor');
      bell.setAttribute('stroke-width', '2');
      bell.setAttribute('stroke-linecap', 'round');
      const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
      path.setAttribute('d', BELL);
      bell.append(path);
      this.countEl = el('b', 'count');
      this.sevEl = el('span', 'sev');
      this.lineEl = el('span', 'line', 'Reading what waits on you…');
      const plan = el('button', 'plan', 'Plan with me');
      plan.type = 'button';
      plan.addEventListener('click', () => this.dispatchEvent(new CustomEvent('bashy-plan', { bubbles: true })));
      this.replaceChildren(bell, this.countEl, this.sevEl, this.lineEl, plan);
      if (this.requestsData !== undefined || this.summaryData !== undefined) this.render();
      this.unsubscribe = window.bashyBoard?.subscribe(board => {
        if (Array.isArray(board?.needs_you)) this.requests = board.needs_you;
        if (board?.needs !== undefined) this.needs = board.needs;
      });
    }
    disconnectedCallback() { this.unsubscribe?.(); this.unsubscribe = null; this.built = false; }

    // requests is needs_you: the open requests waiting on the owner.
    set requests(list) {
      const hadRequests = Array.isArray(this.requestsData);
      this.requestsData = Array.isArray(list) ? list : [];
      if (!hadRequests && this.summaryData) {
        this.otherCount = Math.max(0, (this.summaryData.count ?? 0) - this.requestsData.length);
      }
      this.render();
    }

    // needs is the agenda summary record: {count, severity, line, by_severity}.
    set needs(n) {
      if (n !== this.summaryData) {
        this.summaryData = n || null;
        this.otherCount = n
          ? (Array.isArray(this.requestsData) ? Math.max(0, (n.count ?? 0) - this.requestsData.length) : (n.count ?? 0))
          : 0;
      }
      this.render();
    }

    render() {
      if (!this.countEl) return;
      const n = this.summaryData;
      if (!Array.isArray(this.requestsData)) {
        if (!n) return;
        const sev = WORDS[n.severity] ? n.severity : 'grey';
        this.dataset.severity = sev;
        this.countEl.textContent = String(n.count ?? 0);
        this.sevEl.textContent = WORDS[sev];
        this.lineEl.replaceChildren(document.createTextNode(n.line || ''));
        return;
      }
      const reqs = this.requestsData;
      const reqSev = worstRequestsSeverity(reqs);
      const sumSev = (reqs.length > 0 || this.otherCount > 0) && WORDS[n?.severity] ? n.severity : 'none';
      const sev = RANK[reqSev] >= RANK[sumSev] ? reqSev : sumSev;
      this.dataset.severity = sev;
      this.countEl.textContent = String(reqs.length);
      this.sevEl.textContent = WORDS[sev];

      let headline;
      if (reqs.length === 0) {
        headline = 'No open requests waiting on you.';
      } else {
        const newest = newestRequest(reqs);
        const title = cleanTitle(newest?.title || newest?.kind || newest?.id);
        headline = reqs.length === 1
          ? '1 open request: ' + title
          : reqs.length + ' open requests · latest: ' + title;
      }
      const parts = [el('span', 'req', headline)];
      if (this.otherCount > 0 && n?.line) {
        parts.push(document.createTextNode('\n'),
          el('small', 'more', 'Agenda (' + (n.count ?? this.otherCount) + '): ' + n.line));
      }
      this.lineEl.replaceChildren(...parts);
    }
  }
  customElements.define('bashy-needs', BashyNeeds);
})();
