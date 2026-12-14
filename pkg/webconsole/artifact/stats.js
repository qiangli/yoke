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
    bashy-stats figure {
      margin:0; padding:.75rem .35rem; text-align:center; background:var(--card);
      display:flex; flex-direction:column; align-items:center; overflow-wrap:anywhere;
    }
    bashy-stats figcaption, bashy-stats th {
      font-weight:650; font-size:.68rem; color:var(--muted-foreground); text-transform:uppercase; letter-spacing:.06em;
    }
    bashy-stats svg[data-gauge] { display:block; width:min(100%,8rem); height:auto; margin:.2rem 0; }
    bashy-stats[compact] svg[data-gauge] { width:min(100%,6.3rem); }
    bashy-stats figure span { font-weight:600; font-size:.75rem; }
    bashy-stats figure small { font-size:.7rem; color:var(--muted-foreground); }
    bashy-stats code { font-size:.68rem; font-weight:400; color:var(--muted-foreground); overflow-wrap:anywhere; }
    bashy-stats .stats-command { display:block; margin:.28rem .3rem .45rem; }
    bashy-stats details { background:var(--card); border-radius:.65rem; border:1px solid var(--border); margin-top:.45rem; }
    bashy-stats summary { cursor:pointer; font-weight:620; padding:.55rem .8rem; }
    bashy-stats summary:focus-visible { outline:2px solid var(--primary); border-radius:inherit; }
    bashy-stats summary code { margin-inline-start:.8rem; }
    bashy-stats [data-alarm] summary, bashy-stats .limited { color:var(--instrument-warn); }
    bashy-stats [data-alarm] summary::marker { color:currentColor; }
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
      bashy-stats figure { grid-column:span 2; padding:.5rem .2rem; }
      bashy-stats figure:nth-last-child(-n+2) { grid-column:span 3; }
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
  const bytes = value => {
    if (number(value) == null) return '—';
    const units = ['B','KiB','MiB','GiB','TiB','PiB'];
    let i = 0;
    while (value >= 1024 && i < units.length-1) { value /= 1024; i++; }
    return Math.round(value * 10) / 10 + ' ' + units[i];
  };
  const reset = t => Number.isFinite(Date.parse(t))
    ? new Date(t).toLocaleString(undefined, {month:'short',day:'numeric',hour:'numeric',minute:'2-digit'}) : '—';
  const high = p => ['elevated','critical','high','warning'].includes(p);
  const limited = q => ['rate-limited','throttled','exhausted','cooldown'].includes(q.status);
  // Headroom on the wire is a fraction. Missing or stale measurements are
  // never a zero reading, and inferred usage is not a fresh quota estimate.
  const remaining = q => q.status === 'stale' || String(q.stale) === 'true' ? null : number(q.headroom);
  const freePercent = item => number(item?.used_percent) == null ? null : 100 - item.used_percent;
  const headroom = q => remaining(q) == null ? null : remaining(q) * 100;

  function gauge(key, label, pct, detail, note, warn) {
    const fig = el('figure');
    const dial = svg('svg', {viewBox:'0 0 144 80', 'data-gauge':key, role:'img',
      'aria-label':label+' '+(pct == null ? 'unavailable' : percent(pct))});
    const arc = {d:'M 10 70 A 62 62 0 0 1 134 70', fill:'none', pathLength:100, 'stroke-width':9, 'stroke-linecap':'round'};
    dial.append(svg('path', {...arc,stroke:'var(--border)'}));
    const value = Math.min(100, Math.max(0,pct));
    if (value > 0) dial.append(svg('path', {...arc, stroke:warn ? 'var(--instrument-warn)' : 'var(--primary)', 'stroke-dasharray':value+' 100'}));
    dial.append(svg('path', {d:'M 19 70 A 53 53 0 0 1 125 70', pathLength:100,
      fill:'none', stroke:'var(--muted-foreground)', 'stroke-width':3, 'stroke-dasharray':'0.6 9.4', opacity:.65}));
    const reading = svg('text', {x:72,y:67,fill:'var(--foreground)','text-anchor':'middle','font-size':24,'font-weight':650});
    reading.textContent = percent(pct);
    dial.append(reading);
    fig.append(el('figcaption',label),dial,el('span',detail),el('small',note));
    return fig;
  }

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
  function alarm(block, labels, items) {
    block.hidden = !items.length;
    block.dataset.count = items.length;
    block.querySelector('summary span').textContent = labels;
    block.querySelector('ul').replaceChildren(...items.map(s=>el('li',s)));
  }

  class BashyStats extends HTMLElement {
    connectedCallback() {
      this.dials = el('div');
      this.dials.className = 'instruments';
      this.dials.append(el('figure','Waiting for readings…'));
      const command = el('code','bashy steward dashboard --json --expand resources,utilization,quota');
      command.className = 'stats-command';
      this.resources = section('Resources','bashy resources system --json');
      this.resources.dataset.alarm = 'resources';
      this.resources.append(el('code','bashy resource pressure evaluate'));
      this.resources.lastChild.className = 'stats-command';
      this.throttled = section('Throttled accounts','bashy model quota --refresh');
      this.throttled.dataset.alarm = 'throttled';
      for (const block of [this.resources,this.throttled]) { block.hidden = true; block.append(el('ul')); }
      this.vendors = section('Vendors','bashy model quota --json');
      this.vendors.dataset.vendors = '';
      this.vendors.open = !this.hasAttribute('compact');
      const wrap = el('div'), table = el('table'), head = table.createTHead().insertRow();
      wrap.className = 'vendor-scroll';
      for (const label of ['Vendor','Plan / account','Window','Used','Headroom','Reset (local)','Status']) head.append(el('th',label));
      this.body = table.createTBody();
      wrap.append(table);
      this.vendors.append(wrap);
      this.replaceChildren(el('style',style),this.dials,command,this.resources,this.throttled,this.vendors);
      this.unsubscribe = window.bashyBoard.subscribe(board => this.update(board));
    }
    disconnectedCallback() { this.unsubscribe?.(); }

    update(board) {
      const resources = window.bashyBoard.rows(board,'resources');
      const quota = window.bashyBoard.rows(board,'quota');
      const accounts = new Map();
      for (const q of quota) {
        if (String(q.configured)==='false') continue;
        const id = q.account || q.label || q.provider;
        if (!accounts.has(id)) accounts.set(id,[]);
        accounts.get(id).push(q);
      }
      const tightest = (a,b) => (remaining(a) ?? Infinity) - (remaining(b) ?? Infinity);
      const vendors = [], throttled = [];
      let fuel;
      for (const [id, windows] of accounts) {
        windows.sort(tightest);
        const first = windows[0];
        if (remaining(first)!=null && (!fuel || tightest(first,fuel)<0)) fuel = first;
        const limitedWindow = windows.find(limited);
        if (limitedWindow) throttled.push(id+' · '+limitedWindow.status+' · reset '+reset(limitedWindow.reset_at));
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
      alarm(this.throttled, 'Throttled accounts · '+throttled.length, throttled);
      const alarms = resources.filter(r=>high(r.pressure));
      const names = alarms.map(r=>r.subsystem?.startsWith('disk ') ? 'Low disk space' : r.subsystem === 'memory' ? 'Low memory' : r.subsystem+' pressure');
      alarm(this.resources,[...new Set(names)].join(' · '),alarms.map(r=>[r.subsystem,r.pressure,r.used+' used',r.detail].join(' · ')));

      const {memory, cpu, disks=[]} = board.resources || {};
      const disk = (disks || []).reduce((a,b)=>!a || b.used_percent > a.used_percent ? b : a,null);
      const utilization = board.utilization || {}, cap = utilization.capacity || {};
      const active = number(cap.busy), idle = number(cap.idle);
      const capacity = active != null && idle != null ? active + idle : number(cap.total);
      const diskPressure = resources.find(r=>r.subsystem==='disk '+disk?.mount)?.pressure;
      this.dials.replaceChildren(
        gauge('utilization','Agents',capacity && active != null ? 100*active/capacity : null, capacity==null || active==null ? 'No readings' : active+' / '+capacity+' busy', utilization.verdict || 'Unavailable'),
        gauge('cpu','CPU',number(cpu?.usage_percent), 'Load '+(cpu?.load_average?.join(' · ') || '—'),cpu?.pressure || 'Unavailable',high(cpu?.pressure)),
        gauge('memory','Memory free',freePercent(memory),bytes(memory?.available_bytes)+' free',memory?.pressure || 'Unavailable',high(memory?.pressure)),
        gauge('disk','Disk free',freePercent(disk),bytes(disk?.free_bytes)+' free',disk?.mount || 'Unavailable',high(diskPressure)),
        gauge('fuel','Quota left',fuel ? headroom(fuel) : null,fuel?.account || 'Unmeasured',fuel ? 'Reset '+reset(fuel.reset_at) : 'No fresh estimate',fuel && (limited(fuel) || !!fuel.immune))
      );
    }
  }
  customElements.define('bashy-stats',BashyStats);
})();
