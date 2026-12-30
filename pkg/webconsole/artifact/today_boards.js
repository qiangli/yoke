// The signed-in shell owns transport. The opaque frame gets records only.
window.todayBoards = function ({menu, account, machine, draft, rooms, closeMenu}) {
  const dialog = document.createElement('dialog');
  dialog.id = 'today-boards';
  dialog.innerHTML = `<style>
    #today-boards {box-sizing:border-box;width:min(960px,96vw);max-width:96vw;max-height:92dvh;margin:auto;padding:0;color:var(--ink,#202734);background:var(--paper,white);border:0;border-radius:16px;font:16px system-ui;box-shadow:0 12px 42px #0003}
    #today-boards::backdrop {background:#16233566}
    #today-boards header {position:sticky;top:0;display:flex;align-items:center;justify-content:space-between;background:inherit;padding:16px 20px;border-bottom:1px solid #8894a444}
    #today-boards h2 {margin:0;font:650 21px system-ui}
    #today-boards button {font:inherit;color:inherit;background:none;border:1px solid #8894a477;border-radius:9px;padding:6px 12px;cursor:pointer}
    #today-boards p {padding:0 20px}
    #today-boards iframe {display:block;border:0;width:100%;min-height:0}
    #today-boards iframe[hidden],#today-boards p:empty {display:none}
  </style><header><h2></h2><button type="button">Close</button></header><p role="status"></p><iframe sandbox="allow-scripts" hidden></iframe>`;
  document.body.append(dialog);
  const frame = dialog.querySelector('iframe'), status = dialog.querySelector('p');
  dialog.querySelector('button').onclick = () => dialog.close();
  let op, pin, record, ready, timer, pendingDraft, generation = 0;
  const next = new Map();
  function reset() {
    ++generation;
    clearTimeout(timer);
    op = record = ready = null;
    frame.hidden = true;
    frame.removeAttribute('srcdoc');
  }
  dialog.addEventListener('close', () => { if (!dialog.open) reset(); });
  function draw() {
    if (ready && record) {
      frame.hidden = false;
      frame.contentWindow.postMessage(record, '*');
    }
  }
  window.addEventListener('message', e => {
    const m = e.data;
    if (!dialog.open || e.source !== frame.contentWindow || e.origin !== 'null' ||
        !m || typeof m !== 'object' || pin !== machine()) return;
    const n = Object.keys(m).length;
    if (m.type === 'ready' && n === 1) {
      ready = true;
      draw();
    } else if (m.type === 'height' && n === 2 && Number.isFinite(m.height)) {
      frame.style.height = Math.max(60, Math.min(30000, m.height)) + 'px';
    } else if (m.type === 'ask-in-chat' && n === 3 && record?.op === 'team' &&
        typeof m.member === 'string' && /^[a-z0-9][a-z0-9_.-]{0,63}$/i.test(m.member) &&
        Number.isSafeInteger(m.sprint) && m.sprint > 0 &&
        record.members.some(row => row.name === m.member) && record.sprint_ids.includes(m.sprint)) {
      dialog.close();
      pendingDraft = draft('Please assign ' + m.member + ' to sprint #' + m.sprint + '.') ? pin : null;
    }
  });
  async function request(path) {
    const res = await fetch('/api/today/' + path, {
      method:'POST', cache:'no-store', credentials:'same-origin', redirect:'error',
      headers:{'Content-Type':'application/json','X-Today-Account':account,'X-Today-Machine':pin},
      body:JSON.stringify({op})
    });
    if (!res.ok) throw new Error((await res.json()).error || 'Could not load this page.');
    return res;
  }
  let busy = false;
  async function refresh() {
    clearTimeout(timer);
    if (!op || !dialog.open || document.hidden || busy) return;
    if (pin !== machine()) return dialog.close();
    const key = pin + '/' + op;
    const delay = next.get(key) - Date.now();
    if (delay > 0) {
      if (!record) status.textContent = 'Refreshing in ' + Math.ceil(delay / 1000) + ' seconds…';
      timer = setTimeout(refresh, record ? delay : Math.min(1000, delay));
      return;
    }
    if (!record) status.textContent = 'Waiting for your computer…';
    const id = generation;
    next.set(key, Date.now() + 15000);
    busy = true;
    try {
      if (!frame.hasAttribute('srcdoc')) {
        const html = await (await request('frame')).text();
        if (id !== generation || document.hidden || pin !== machine()) return;
        frame.srcdoc = html;
      }
      const data = await (await request(op)).json();
      if (id !== generation || pin !== machine()) return;
      if (data.op !== op || data.read_only !== true) throw new Error('Update bashy and the outpost on your computer.');
      status.textContent = '';
      record = data;
      draw();
    } catch (err) {
      if (id === generation) {
        record = null;
        frame.hidden = true;
        status.textContent = err.message;
      }
    } finally {
      if (id === generation) {
        busy = false;
        timer = setTimeout(refresh, 15000);
      }
    }
  }
  document.addEventListener('visibilitychange', refresh);
  function open(key, label) {
    closeMenu();
    reset();
    busy = false;
    pin = machine();
    op = key;
    dialog.querySelector('h2').textContent = frame.title = label;
    status.textContent = 'Waiting for your computer…';
    dialog.showModal();
    refresh();
  }
  for (const [key, label] of [['sprint','Sprint'],['team','Team'],['meet','Rooms']]) {
    const link = document.createElement('a');
    link.textContent = label;
    link.href = '#' + key;
    if (key === 'meet' && rooms) {
      link.href = '/view/meet';
      const age = () => {
        const minutes = Math.max(0, Math.floor((Date.now() - Date.parse(rooms)) / 60000));
        link.textContent = label + ' · copy ' + (minutes ? minutes + ' min ago' : 'just now');
      };
      age();
      setInterval(age, 60000);
    } else link.onclick = e => {
      e.preventDefault();
      if (key !== 'meet') return open(key, label);
      closeMenu();
      reset();
      dialog.querySelector('h2').textContent = label;
      status.textContent = 'No Rooms copy has been sent yet.';
      dialog.showModal();
    };
    menu.append(link);
  }
  return {
    selected() {
      if (op && dialog.open && !pin && machine()) open(op, frame.title);
    },
    changed() { pendingDraft = null; dialog.close(); },
    sent() {
      if (pendingDraft && pendingDraft === machine()) open('team', 'Team');
      pendingDraft = null;
    }
  };
};
