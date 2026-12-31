// One live room card per row. Session ids, never vendor names, address the controls.
(() => {
  const endpoint = (id, action) => new URL('api/sessions/' + encodeURIComponent(id) + '/' + action, document.baseURI);
  const runNumber = row => row.mode === 'weave' && /^weave-(\d+)-\d+$/.exec(row.id)?.[1];
  const template = document.createElement('template');
  template.innerHTML = `
    <style>
      bashy-agents { display:block; min-width:0; color:var(--foreground); font-size:.88rem }
      bashy-agents [hidden], bashy-agents[dock] .ba-steer { display:none }
      bashy-agents button, bashy-agents .ba-steer input { font:inherit; color:inherit; background:var(--card); border:1px solid var(--border); border-radius:.55rem; padding:.45rem .7rem }
      bashy-agents button { cursor:pointer; overflow-wrap:anywhere }
      bashy-agents button:hover:not(:disabled), bashy-agents button[aria-expanded=true] { background:color-mix(in srgb,var(--primary) 7%,var(--card)); border-color:var(--primary) }
      bashy-agents button:disabled { cursor:default; opacity:.5 }
      bashy-agents button:focus-visible, bashy-agents .ba-steer input:focus-visible { outline:2px solid var(--primary); outline-offset:2px }
      bashy-agents code, bashy-agents small { display:block; color:var(--muted-foreground); font-size:.76rem; line-height:1.5; overflow-wrap:anywhere }
      bashy-agents .ba-list { display:grid; grid-template-columns:minmax(0,1fr); gap:.4rem }
      bashy-agents [data-session] { text-align:left; display:grid; grid-template-columns:minmax(0,1fr) minmax(0,1.2fr) minmax(0,1fr); gap:.75rem; align-items:center; padding:.78rem 1rem }
      bashy-agents .ba-role { color:var(--primary); font-weight:600; text-transform:capitalize }
      bashy-agents .ba-task { white-space:nowrap; overflow:hidden; text-overflow:ellipsis; display:block }
      bashy-agents .ba-drawer { border:1px solid var(--border); border-radius:.65rem; background:var(--card); padding:.7rem; overflow-wrap:anywhere }
      bashy-agents .ba-tools, bashy-agents .ba-steer { display:flex; align-items:center; gap:.55rem; flex-wrap:wrap }
      bashy-agents .ba-tools strong, bashy-agents .ba-steer input { flex:1 1 10rem; min-width:0 }
      bashy-agents .ba-terminal { margin:.7rem 0; height:clamp(12rem,40vh,32rem); overflow:auto; background:#0b0b0d; padding:.4rem; border-radius:.35rem }
      bashy-agents [data-action=kill] { color:var(--warn) }
      bashy-agents [role=status] { margin:.4rem 0; color:var(--muted-foreground) }
      @media(max-width:680px) { bashy-agents [data-session] { grid-template-columns:minmax(0,1fr) minmax(0,1fr) } bashy-agents [data-session] > :last-child { grid-column:1/-1 } }
    </style>
    <div class="ba-list">Reading sessions…</div>
    <section class="ba-drawer" hidden aria-label="Session console">
      <div class="ba-tools">
        <strong></strong>
        <button type="button" data-action="interrupt">Interrupt<code></code></button>
        <button type="button" data-action="pause">Pause<code></code></button>
        <button type="button" data-action="resume">Resume<code></code></button>
        <button type="button" data-action="kill">Kill<code></code></button>
        <button type="button" data-action="close">Close<code>End attach</code></button>
      </div>
      <div class="ba-terminal"></div>
      <form class="ba-steer">
        <input aria-label="Steer session" placeholder="Send a line to this session" required autocomplete="off">
        <button data-action="steer">Steer<code></code></button>
      </form>
    </section>
    <div role="status"></div>`;

  class BashyAgents extends HTMLElement {
    connectedCallback() {
      this.dataset.gaugeDetail = 'sessions';
      this.replaceChildren(template.content.cloneNode(true));
      this.list = this.querySelector('.ba-list');
      this.drawer = this.querySelector('.ba-drawer');
      this.status = this.querySelector('[role=status]');
      this.host = this.querySelector('.ba-terminal');
      this.input = this.querySelector('.ba-steer input');
      this.paused = new Map();
      this.rows = [];
      this.drawer.querySelector('.ba-tools').onclick = e => {
        const action = e.target.closest('button')?.dataset.action;
        if (action === 'close') this.close();
        else if (action) this.send(action).catch(() => {});
      };
      this.drawer.querySelector('form').onsubmit = e => {
        e.preventDefault();
        this.steer(this.input.value).catch(() => {});
      };
      this.unsubscribe = window.bashyBoard.subscribe(board => {
        this.rows = window.bashyBoard.rows(board, 'sessions');
        this.render();
      });
    }

    disconnectedCallback() {
      this.unsubscribe?.();
      this.close();
    }

    render() {
      // A pause stops the wrapper and removes its card. Retain the original
      // id for Resume until the server confirms a successful relaunch.
      const cards = new Map(this.rows.map(row => [row.id, row]));
      for (const [id, row] of this.paused) cards.set(id, row);
      const buttons = new Map(Array.from(this.list.children, el => [el.dataset.session, el]));
      if (!buttons.size) this.list.textContent = '';
      for (const [id, row] of cards) {
        let button = buttons.get(id);
        if (!button) {
          button = document.createElement('button');
          button.type = 'button';
          button.dataset.session = id;
          button.innerHTML = '<span><strong></strong><small></small><span class="ba-badge"></span></span><span><span class="ba-role"></span><span class="ba-task"></span></span><span><b></b><code></code></span>';
          button.onclick = () => this.open(button.row);
          this.list.append(button);
        }
        buttons.delete(id);
        button.row = row;
        button.setAttribute('aria-expanded', String(this.selected?.id === id));
        button.querySelector('strong').textContent = row.display_name || id;
        button.querySelector('small').textContent = row.badge ? row.badge.about || '' : [row.tool, row.model].filter(Boolean).join(' · ');
        button.querySelector('.ba-badge').replaceChildren(...row.badge ? [window.bashyBoard.agentBadge(row.badge, {still:true})] : []);
        button.querySelector('.ba-role').textContent = [row.role, +row.sprint > 0 && '#'+row.sprint].filter(Boolean).join(' · ');
        const task = button.querySelector('.ba-task');
        task.textContent = task.title = row.task || row.mode;
        button.querySelector('b').textContent = [row.activity || row.state, row.activity && row.state === 'stalled' && 'stalled', row.state === "stalled" && window.bashyBoard.dur(+row.age_seconds), row.reach].filter(Boolean).join(' · ');
        button.querySelector('code').textContent = this.paused.has(id) ? 'bashy weave resume --run '+runNumber(row) : 'bashy chat attach '+id;
      }
      for (const button of buttons.values()) button.remove();
      if (!cards.size) this.list.textContent = 'No live sessions · bashy chat sessions --json';
    }

    open(row) {
      this.disconnectTerminal();
      this.selected = row;
      const {id} = row, run = runNumber(row), paused = this.paused.has(id);
      this.drawer.hidden = false;
      this.drawer.querySelector('strong').textContent = id;
      this.input.value = '';
      this.input.disabled = paused;
      for (const button of this.drawer.querySelectorAll('button')) {
        const action = button.dataset.action;
        const weave = ['pause','resume','kill'].includes(action);
        button.hidden = weave && (!run || (action === 'resume') !== paused);
        button.disabled = action !== 'close' && (this.busy || (paused && !weave));
        button.querySelector('code').textContent = action === 'close' ? 'End bashy chat attach '+id :
          weave ? 'bashy weave '+action+(action === 'kill' ? ' '+run+' --yes' : ' --run '+run) :
          'bashy chat '+action+' '+id;
      }
      this.host.hidden = paused || String(row.attachable) !== 'true';
      this.status.textContent = paused ? 'Paused' : this.host.hidden ? 'No capture · bashy chat sessions --json' : 'Connecting…';
      if (!this.host.hidden) this.attach(id);
      this.render();
      this.drawer.scrollIntoView({block:'nearest'});
      this.notify(id);
    }

    notify(id) {
      window.dispatchEvent(new CustomEvent('bashy-session', {detail:{id}}));
    }

    close() {
      if (!this.selected) return;
      this.disconnectTerminal();
      this.selected = null;
      this.drawer.hidden = true;
      this.status.textContent = '';
      this.render();
      this.notify('');
    }

    disconnectTerminal() {
      this.socket?.close();
      this.socket = null;
      this.observer?.disconnect();
      this.term?.dispose();
      this.term = null;
      this.host.replaceChildren();
    }

    attach(id) {
      const term = this.term = new Terminal({disableStdin:true, fontSize:13, theme:{background:'#0b0b0d'}});
      const fit = new FitAddon.FitAddon();
      term.loadAddon(fit);
      term.open(this.host);
      // A known PTY geometry takes precedence over fitting the drawer.
      this.observer = new ResizeObserver(() => fit.fit());
      this.observer.observe(this.host);
      const url = endpoint(id,'console');
      url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
      const ws = this.socket = new WebSocket(url);
      ws.binaryType = 'arraybuffer';
      ws.onopen = () => { if (this.socket === ws) this.status.textContent = 'Attached · '+id; };
      ws.onmessage = event => {
        if (this.socket !== ws) return;
        if (event.data instanceof ArrayBuffer) return term.write(new Uint8Array(event.data));
        const frame = JSON.parse(event.data);
        if (frame.type === 'geometry' && frame.cols && frame.rows) {
          this.observer.disconnect();
          term.resize(frame.cols,frame.rows);
        } else if (frame.type === 'reset') term.reset();
        else if (frame.type === 'end') ws.close();
      };
      ws.onclose = () => {
        if (this.socket === ws) this.status.textContent = 'Disconnected · sign in as owner and retry bashy chat attach '+id;
      };
    }

    steer(text) { return this.send('steer', text); }

    async send(action, text) {
      const row = this.selected;
      if (!row || this.busy || (this.paused.has(row.id) && action !== 'resume')) throw new Error('Select an active session and wait for pending controls.');
      if (action === 'kill' && !window.confirm('Kill '+row.id+'? bashy weave kill '+runNumber(row)+' --yes')) return;
      this.busy = true;
      for (const button of this.drawer.querySelectorAll('button')) {
        button.disabled = button.dataset.action !== 'close';
      }
      this.status.textContent = 'Sending '+action+'…';
      try {
        const response = await fetch(endpoint(row.id, action), {
          method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({text})
        });
        const data = await response.json();
        if (!response.ok) throw new Error(data.error || 'Sign in as owner and retry.');
        if (action === 'pause') this.paused.set(row.id,{...row, state:'paused', reach:''});
        if (action === 'resume') this.paused.delete(row.id);
        this.render();
        if (this.selected?.id === row.id) {
          if (action === 'pause') this.open(this.paused.get(row.id));
          if (action === 'resume' || action === 'kill') this.close();
          if (action === 'steer' && this.input.value === text) this.input.value = '';
          this.status.textContent = row.id+' · '+(data.queued ? 'queued' : action+' sent');
        }
        return data;
      } catch (err) {
        if (this.selected?.id === row.id) this.status.textContent = err.message;
        throw err;
      } finally {
        this.busy = false;
        for (const b of this.drawer.querySelectorAll('button')) {
          b.disabled = this.paused.has(this.selected?.id) && ['steer','interrupt'].includes(b.dataset.action);
        }
      }
    }
  }
  customElements.define('bashy-agents', BashyAgents);
})();
