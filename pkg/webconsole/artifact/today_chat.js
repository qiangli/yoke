(function () {
  'use strict';

  const IDLE_REFRESH_MS = 15000;
  const WORKING_REFRESH_MS = 1500;
  const slot = document.getElementById('today-chat-slot');
  if (!slot) return;

  const style = document.createElement('style');
  style.textContent = [
    '#today-chat-card { border: 1px solid var(--border); border-radius: 12px; background: var(--card); display: flex; flex-direction: column; min-height: 420px; }',
    '#today-chat-head { padding: .75rem 1rem; border-bottom: 1px solid var(--border); font-weight: 600; display: flex; justify-content: space-between; align-items: center; gap: .5rem; }',
    '#today-chat-title-wrap { display: flex; align-items: center; gap: .5rem; }',
    '#today-chat-change { font: inherit; font-size: .75rem; font-weight: 400; padding: .15rem .45rem; border-radius: 6px; border: 1px solid var(--border); background: var(--background); color: var(--muted-foreground); cursor: pointer; }',
    '#today-chat-change[hidden] { display: none; }',
    '#today-chat-state-wrap { display: flex; align-items: center; gap: .4rem; }',
    '#today-chat-state { font-size: .8rem; font-weight: 400; color: var(--muted-foreground); }',
    '.tc-action-btn, #today-chat-retry { font: inherit; font-size: .78rem; padding: .22rem .6rem; border-radius: 6px; border: 1px solid var(--border); background: var(--background); color: var(--foreground); cursor: pointer; text-decoration: none; display: inline-block; }',
    '#today-chat-retry[hidden], #today-chat-signin[hidden], #today-chat-picker[hidden] { display: none; }',
    '#today-chat-picker { padding: .85rem 1rem; border-bottom: 1px solid var(--border); background: var(--background); display: flex; flex-direction: column; gap: .55rem; font-size: .9rem; }',
    '#today-chat-picker h3 { margin: 0; font-size: .95rem; }',
    '#today-chat-picker p { margin: 0; font-size: .82rem; color: var(--muted-foreground); }',
    '.tc-pick-row { display: flex; justify-content: space-between; align-items: center; gap: .5rem; padding: .45rem .6rem; border: 1px solid var(--border); border-radius: 8px; background: var(--card); }',
    '#today-chat-list { flex: 1; padding: .75rem 1rem; display: flex; flex-direction: column; gap: .6rem; overflow-y: auto; max-height: 520px; }',
    '.tc-empty { font-size: .88rem; color: var(--muted-foreground); }',
    '.tc-msg { padding: .55rem .75rem; border-radius: 10px; background: var(--muted); overflow-wrap: anywhere; white-space: pre-wrap; font-size: .92rem; }',
    '.tc-msg.tc-owner { align-self: flex-end; background: var(--primary); color: #fff; }',
    '.tc-msg.tc-error { border: 1px solid var(--warn); background: var(--background); }',
    '.tc-msg-retry { margin-top: .4rem; }',
    '.tc-who { font-size: .75rem; color: var(--muted-foreground); margin-bottom: .15rem; }',
    '.tc-msg.tc-owner .tc-who { color: rgba(255,255,255,.85); }',
    '#today-chat-form { display: flex; gap: .5rem; padding: .75rem; border-top: 1px solid var(--border); }',
    '#today-chat-input { flex: 1; min-width: 0; font: inherit; padding: .45rem .65rem; border-radius: 8px; border: 1px solid var(--border); background: var(--background); color: var(--foreground); }',
    '#today-chat-send { font: inherit; padding: .45rem .85rem; border-radius: 8px; border: 0; background: var(--primary); color: #fff; cursor: pointer; }'
  ].join('\n');
  document.head.append(style);

  const card = document.createElement('div');
  card.id = 'today-chat-card';

  const head = document.createElement('div');
  head.id = 'today-chat-head';
  const titleWrap = document.createElement('span');
  titleWrap.id = 'today-chat-title-wrap';
  const title = document.createElement('span');
  title.id = 'today-chat-title';
  title.textContent = 'Assistant';
  const changeBtn = document.createElement('button');
  changeBtn.id = 'today-chat-change';
  changeBtn.type = 'button';
  changeBtn.textContent = 'Change';
  changeBtn.hidden = true;
  titleWrap.append(title, changeBtn);

  const stateWrap = document.createElement('span');
  stateWrap.id = 'today-chat-state-wrap';
  const stateEl = document.createElement('span');
  stateEl.id = 'today-chat-state';
  const signInLink = document.createElement('a');
  signInLink.id = 'today-chat-signin';
  signInLink.className = 'tc-action-btn';
  signInLink.textContent = 'Sign in';
  signInLink.href = 'login?next=%2Ftoday%2F';
  signInLink.hidden = true;
  const retryBtn = document.createElement('button');
  retryBtn.id = 'today-chat-retry';
  retryBtn.type = 'button';
  retryBtn.textContent = 'Try again';
  retryBtn.hidden = true;
  stateWrap.append(stateEl, signInLink, retryBtn);
  head.append(titleWrap, stateWrap);

  const picker = document.createElement('div');
  picker.id = 'today-chat-picker';
  picker.hidden = true;

  const list = document.createElement('div');
  list.id = 'today-chat-list';
  list.setAttribute('aria-live', 'polite');

  const form = document.createElement('form');
  form.id = 'today-chat-form';
  const input = document.createElement('input');
  input.id = 'today-chat-input';
  input.type = 'text';
  input.placeholder = 'Write a message…';
  input.autocomplete = 'off';
  const sendBtn = document.createElement('button');
  sendBtn.id = 'today-chat-send';
  sendBtn.type = 'submit';
  sendBtn.textContent = 'Send';
  form.append(input, sendBtn);

  const to = document.createElement('select');
  to.id = 'today-chat-to';
  to.style.maxWidth = '85%';
  const label = document.createElement('label');
  label.style.padding = '.6rem 1rem';
  label.append('To ', to);
  let seatKey = '';
  function updateSeats(seats) {
    const key = JSON.stringify(seats);
    if (!seats || key === seatKey) return;
    seatKey = key;
    const chosen = to.value;
    to.replaceChildren();
    for (const seat of seats) {
      const option = document.createElement('option');
      option.value = seat.id;
      option.textContent = seat.id.replace(':', ' · sprint #') + ' · ' +
        (seat.name || 'Vacant') + ' — ' + seat.task;
      to.append(option);
    }
    if (chosen) {
      if (!seats.some(s => s.id === chosen)) {
        const missing = new Option('Seat unavailable. Choose another', chosen);
        missing.disabled = true;
        to.append(missing);
      }
      to.value = chosen;
    }
  }
  const launch = document.createElement('details');
  launch.hidden = true;
  launch.style.padding = '.4rem 1rem';
  const summary = document.createElement('summary');
  summary.textContent = 'Start a session';
  const startForm = document.createElement('form');
  startForm.style.cssText = 'display:grid;gap:.5rem;padding:.6rem 0';
  const member = document.createElement('select');
  member.setAttribute('aria-label', 'Team member');
  const project = document.createElement('select');
  project.setAttribute('aria-label', 'Project');
  const purpose = document.createElement('input');
  purpose.placeholder = 'What should this session work on?';
  purpose.maxLength = 140;
  purpose.required = true;
  const unattended = document.createElement('input');
  unattended.type = 'checkbox';
  unattended.autocomplete = 'off';
  const consent = document.createElement('label');
  consent.append(unattended, ' Allow unattended work for this session');
  const start = document.createElement('button');
  start.textContent = 'Start session';
  start.disabled = true;
  const notice = document.createElement('span');
  notice.setAttribute('role', 'status');
  startForm.append(member, project, purpose, consent, start, notice);
  launch.append(summary, startForm);
  launch.addEventListener('toggle', async function () {
    if (!launch.open) return;
    start.disabled = true;
    member.replaceChildren();
    project.replaceChildren();
    notice.textContent = 'Checking team…';
    try {
      const projects = await fetch('api/today/chat/projects', {cache:'no-store'});
      if (!projects.ok) throw new Error();
      for (const item of await projects.json()) project.append(new Option(item.name, item.id));
      if (!project.value) {
        notice.textContent = 'No project. Run bashy sprint track N in a Git checkout, then reopen.';
        return;
      }
      const res = await fetch('api/team', {cache: 'no-store'});
      if (!res.ok) throw new Error();
      const data = await res.json();
      for (const m of data.members || []) {
        if (!m.working) member.append(new Option(m.nick || m.name, m.name));
      }
      for (const m of data.addable || []) {
        const option = new Option('Add ' + m.label, m.name);
        option.dataset.add = 'yes';
        member.append(option);
      }
      start.disabled = !member.value;
      notice.textContent = member.value ? '' : 'No available members. Check Team.';
    } catch (_) { notice.textContent = 'Could not load members. Reopen to retry.'; }
  });
  startForm.addEventListener('submit', async function (event) {
    event.preventDefault();
    if (start.disabled || !purpose.value.trim()) return;
    const option = member.selectedOptions[0];
    const name = option.value;
    start.disabled = true;
    notice.textContent = 'Starting…';
    async function post(path, body) {
      const response = await fetch(path, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(body)});
      const result = await response.json();
      if (!response.ok) throw new Error(result.error);
      return result;
    }
    try {
      if (option.dataset.add) {
        await post('api/team/add', {name});
        delete option.dataset.add;
      }
      const result = await post('api/today/chat/session', {name, project:project.value, task:purpose.value, unattended:unattended.checked});
      await loadMessages();
      to.value = result.seat;
      purpose.value = '';
      unattended.checked = false;
      if (!to.value) { notice.textContent = 'Session started. Refresh to see the new seat.'; return; }
      launch.open = false;
      input.focus();
    } catch (error) {
      notice.textContent = error.message || 'Check Team before retrying.';
      start.disabled = false;
    }
  });
  card.append(head, label, launch, picker, list, form);
  slot.replaceChildren(card);

  // appendSafeText renders untrusted assistant output strictly as plain text
  // plus safe http/https markdown links that show their destination address.
  // No HTML is parsed, no images or external resources are loaded, and
  // javascript: or other schemes remain inert text.
  const linkRe = /\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g;
  function appendSafeText(parent, text) {
    const src = String(text == null ? '' : text);
    let last = 0;
    let m;
    linkRe.lastIndex = 0;
    while ((m = linkRe.exec(src)) !== null) {
      if (m.index > last) {
        parent.append(document.createTextNode(src.slice(last, m.index)));
      }
      const a = document.createElement('a');
      a.href = m[2];
      a.textContent = m[1] + ' (' + m[2] + ')';
      a.target = '_blank';
      a.rel = 'noopener noreferrer';
      parent.append(a);
      last = linkRe.lastIndex;
    }
    if (last < src.length) {
      parent.append(document.createTextNode(src.slice(last)));
    }
  }

  let lastRenderedKey = '';
  const account = slot.dataset.hosted;
  const preference = 'today.computer.' + account;
  let lastFailedSend = null;
  let machine = '';
  let generation = 0;
  const computer = document.createElement('select');
  computer.id = 'today-chat-computer';
  const computerLabel = document.createElement('label');
  computerLabel.style.padding = '.6rem 1rem';
  computerLabel.append('Computer ', computer);
  computerLabel.hidden = true;
  const drafts = new Map();
  function storageKey() { return 'today.pending.' + account + '.' + machine; }
  function restoreDraft() {
    lastFailedSend = drafts.get(machine) || null;
    try {
      lastFailedSend = JSON.parse(sessionStorage.getItem(storageKey())) || lastFailedSend;
    } catch (_) { /* In-memory drafts remain available. */ }
    input.value = lastFailedSend ? lastFailedSend.text : '';
  }
  function showComputers(res) {
    let choices;
    try { choices = JSON.parse(res.headers.get('X-Today-Computers')); } catch (_) { return; }
    if (!Array.isArray(choices) || !choices.length) return;
    const selected = res.headers.get('X-Today-Machine');
    if (selected && !machine) {
      const pending = lastFailedSend;
      if (pending) remember(null);
      machine = selected;
      try { localStorage.setItem(preference, machine); } catch (_) {}
      if (pending) remember({...pending, machine});
    }
    const key = JSON.stringify(choices);
    if (key !== computer.dataset.choices) {
      computer.replaceChildren(...choices.map(c => new Option(c.name, c.id)));
      computer.dataset.choices = key;
    }
    computer.value = machine;
    computerLabel.hidden = false;
    computer.disabled = choices.length === 1 && computer.value !== '';
  }
  if (account) {
    label.before(computerLabel);
    try { machine = localStorage.getItem(preference) || ''; } catch (_) {}
    restoreDraft();
    computer.addEventListener('change', () => {
      if (sendBtn.disabled || !computer.value || computer.value === machine) return;
      if (!lastFailedSend) {
        if (input.value) drafts.set(machine, {text:input.value});
        else drafts.delete(machine);
      }
      machine = computer.value;
      generation++;
      try { localStorage.setItem(preference, machine); } catch (_) {}
      restoreDraft();
      if (lastFailedSend && !lastFailedSend.id) lastFailedSend = null;
      to.replaceChildren();
      seatKey = '';
      title.textContent = 'Assistant';
      stateEl.textContent = 'Checking…';
      renderMessages([]);
      loadMessages();
    });
  }

  function remember(request) {
    lastFailedSend = request;
    if (!account) return;
    if (request) drafts.set(machine, request); else drafts.delete(machine);
    try {
      if (request) sessionStorage.setItem(storageKey(), JSON.stringify(request));
      else sessionStorage.removeItem(storageKey());
    } catch (_) { /* Keep the in-memory draft when browser storage is disabled. */ }
  }

  function hostedRequest(body) {
    return fetch('/api/today/chat/messages', {
      method: 'POST', cache: 'no-store', credentials: 'same-origin', redirect: 'error',
      headers: {'Content-Type':'application/json', 'X-Today-Account':account, 'X-Today-Machine':machine, 'X-Today-Operation':body.op},
      body: JSON.stringify(body)
    });
  }
  function retryPending() {
    const draft = lastFailedSend;
    if (draft) return sendText(draft.text, draft.seat, draft.id);
  }
  input.addEventListener('input', () => {
    if (account && lastFailedSend && input.value !== lastFailedSend.text) remember(null);
  });
  let pollTimer = null;
  let pickerOpened = false;

  function renderMessages(messages) {
    const arr = Array.isArray(messages) ? messages : [];
    const key = JSON.stringify(arr.map(function (m) {
      return [m.role, m.speaker, m.status, m.text, m.ts, m.seat, m.delivery];
    }));
    if (key === lastRenderedKey) return;
    const isFirst = lastRenderedKey === '';
    const nearBottom = isFirst || (list.scrollHeight - list.scrollTop - list.clientHeight < 80);
    lastRenderedKey = key;

    list.replaceChildren();
    if (!arr.length) {
      const empty = document.createElement('div');
      empty.className = 'tc-empty';
      empty.textContent = 'No messages yet. Say hello to start.';
      list.append(empty);
      return;
    }
    let lastOwnerText = '';
    for (const msg of arr) {
      if (msg.role === 'owner') lastOwnerText = msg.text || '';
      const box = document.createElement('div');
      box.className = 'tc-msg' +
        (msg.role === 'owner' ? ' tc-owner' : '') +
        (msg.status === 'error' ? ' tc-error' : '');
      const who = document.createElement('div');
      who.className = 'tc-who';
      who.textContent = msg.role === 'owner' ? 'You' : (msg.speaker || 'Assistant');
      if (msg.seat) who.textContent += ' · ' + msg.seat + ' · ' + msg.status +
        (msg.delivery ? ' · ' + msg.delivery : '');
      const body = document.createElement('div');
      if (msg.status === 'error') {
        body.textContent = msg.text || 'Your assistant could not answer.';
      } else {
        appendSafeText(body, msg.text);
      }
      box.append(who, body);
      if (msg.status === 'error' && lastOwnerText) {
        const retryMsg = document.createElement('button');
        retryMsg.type = 'button';
        retryMsg.className = 'tc-action-btn tc-msg-retry';
        retryMsg.textContent = 'Try again';
        const resendText = lastOwnerText;
        retryMsg.addEventListener('click', function () {
          sendText(resendText, msg.seat || "assistant");
        });
        box.append(retryMsg);
      }
      list.append(box);
    }
    if (nearBottom) {
      list.scrollTop = list.scrollHeight;
    }
  }

  async function openPicker() {
    pickerOpened = true;
    picker.hidden = false;
    picker.replaceChildren();
    const heading = document.createElement('h3');
    heading.textContent = 'Who should be your assistant?';
    const note = document.createElement('p');
    note.textContent = 'Your assistant answers you here and can do work on this computer for you, such as changing files. It cannot approve decisions that are yours.';
    picker.append(heading, note);
    try {
      const res = await fetch('api/today/chat/assistant/options', {
        cache: 'no-store',
        credentials: 'same-origin'
      });
      if (!res.ok) {
        const p = document.createElement('p');
        p.textContent = 'Could not load your team right now.';
        picker.append(p);
        return;
      }
      const data = await res.json();
      const candidates = Array.isArray(data.candidates) ? data.candidates : [];
      if (!candidates.length) {
        const row = document.createElement('div');
        row.className = 'tc-pick-row';
        const txt = document.createElement('span');
        txt.textContent = 'Add someone to your team first';
        const link = document.createElement('a');
        link.className = 'tc-action-btn';
        link.href = 'team/';
        link.textContent = 'Open Team';
        row.append(txt, link);
        picker.append(row);
        return;
      }
      for (const c of candidates) {
        const row = document.createElement('div');
        row.className = 'tc-pick-row';
        const name = document.createElement('span');
        name.textContent = c.label || c.nick || c.name;
        const choose = document.createElement('button');
        choose.type = 'button';
        choose.className = 'tc-action-btn';
        choose.textContent = 'Choose';
        choose.addEventListener('click', async function () {
          choose.disabled = true;
          try {
            const resp = await fetch('api/today/chat/assistant', {
              method: 'POST',
              credentials: 'same-origin',
              headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify({ name: c.name })
            });
            if (resp.ok) {
              picker.hidden = true;
              pickerOpened = false;
              await loadMessages();
            } else {
              const errBody = await resp.json().catch(function () { return {}; });
              stateEl.textContent = (errBody && errBody.error) || 'Could not choose this member right now.';
              choose.disabled = false;
            }
          } catch (e) {
            stateEl.textContent = 'Could not choose this member right now.';
            choose.disabled = false;
          }
        });
        row.append(name, choose);
        picker.append(row);
      }
    } catch (e) {
      const p = document.createElement('p');
      p.textContent = 'Could not load your team right now.';
      picker.append(p);
    }
  }

  changeBtn.addEventListener('click', function () {
    if (!picker.hidden) {
      picker.hidden = true;
      pickerOpened = false;
      return;
    }
    openPicker();
  });

  function schedulePoll(working) {
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
    pollTimer = setTimeout(function () {
      if (!document.hidden) {
        loadMessages();
      } else {
        schedulePoll(false);
      }
    }, working ? (account ? 4000 : WORKING_REFRESH_MS) : IDLE_REFRESH_MS);
  }

  async function loadMessages() {
    const current = generation;
    let working = false;
    try {
      const res = await (account ? hostedRequest({op:'read'}) : fetch('api/today/chat/messages', {
        cache: 'no-store',
        credentials: 'same-origin'
      }));
      if (current !== generation) return;
      if (account) showComputers(res);
      if (!res.ok) {
        const body = await res.json().catch(function () { return {}; });
        if (current !== generation) return;
        if (body && body.sign_in_required) {
          stateEl.textContent = body.error || 'Sign in to chat with your assistant.';
          signInLink.href = body.sign_in_url || 'login?next=%2Ftoday%2F';
          signInLink.hidden = false;
          retryBtn.hidden = true;
          changeBtn.hidden = true;
          schedulePoll(false);
          return;
        }
        signInLink.hidden = true;
        stateEl.textContent = (body && body.error) || 'Assistant is not ready yet';
        retryBtn.hidden = false;
        schedulePoll(false);
        return;
      }
      signInLink.hidden = true;
      const data = await res.json();
      if (current !== generation) return;
      updateSeats(data.seats);
      launch.hidden = !!account || !data.can_start;
      title.textContent = data.assistant_name || 'Assistant';
      changeBtn.hidden = !!account;
      if (!account && data.needs_assistant && !pickerOpened && (!to.value || to.value === 'assistant')) {
        openPicker();
      }
      working = !!data.working;
      stateEl.textContent = working ? 'Assistant is answering…' : (data.status || '');
      retryBtn.hidden = true;
      renderMessages(data.messages || []);
      if (account && data.needs_assistant) {
        stateEl.textContent = 'Choose an assistant in Today on your computer.';
      }
      if (account && lastFailedSend && lastFailedSend.auto && !sendBtn.disabled &&
          !(data.needs_assistant && lastFailedSend.seat === 'assistant')) {
        return retryPending();
      }
    } catch (e) {
      if (current !== generation) return;
      signInLink.hidden = true;
      stateEl.textContent = 'Assistant is not ready yet';
      retryBtn.hidden = false;
    }
    schedulePoll(working);
  }

  async function sendText(text, seat = to.value || 'assistant', id = Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-')) {
    if (sendBtn.disabled) return;
    sendBtn.disabled = true;
    if (account) { computerLabel.inert = true; generation++; }
    stateEl.textContent = 'Sending…';
    retryBtn.hidden = true;
    signInLink.hidden = true;
    try {
      if (account) remember({text, seat, id, machine, auto:true});
      const res = await (account ? hostedRequest({op:'send', text, seat, id}) : fetch('api/today/chat/messages', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ text, seat, id })
      }));
      if (account) showComputers(res);
      if (!res.ok) {
        const body = await res.json().catch(function () { return {}; });
        remember({ text, seat, id, machine, auto:!!body.offline });
        if (account) schedulePoll(false);
        if (body && body.sign_in_required) {
          stateEl.textContent = body.error || 'Sign in to chat with your assistant.';
          signInLink.href = body.sign_in_url || 'login?next=%2Ftoday%2F';
          signInLink.hidden = false;
          retryBtn.hidden = true;
          return;
        }
        if (body && body.needs_assistant) {
          stateEl.textContent = '';
          openPicker();
          return;
        }
        stateEl.textContent = (body && body.error) || 'Could not send right now';
        retryBtn.hidden = false;
        return;
      }
      remember(null);
      if (input.value === text) input.value = '';
      stateEl.textContent = 'Assistant is answering…';
      await loadMessages();
      schedulePoll(true);
    } catch (e) {
      remember({ text, seat, id, machine, auto:true });
      if (account) schedulePoll(false);
      stateEl.textContent = 'Could not send right now';
      retryBtn.hidden = false;
    } finally {
      sendBtn.disabled = false;
      if (account) computerLabel.inert = false;
    }
  }

  retryBtn.addEventListener('click', function () {
    if (lastFailedSend) {
      sendText(lastFailedSend.text, lastFailedSend.seat, lastFailedSend.id);
      return;
    }
    retryBtn.hidden = true;
    stateEl.textContent = 'Checking…';
    loadMessages();
  });

  form.addEventListener('submit', async function (ev) {
    ev.preventDefault();
    const text = input.value;
    if (!text.trim()) return;
    if (account && lastFailedSend && lastFailedSend.text === text) return retryPending();
    await sendText(text);
  });

  loadMessages();
})();
