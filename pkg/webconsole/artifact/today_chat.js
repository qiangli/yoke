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
    '#today-chat-state { font-size: .8rem; font-weight: 400; color: var(--muted-foreground); }',
    '#today-chat-retry { font: inherit; font-size: .78rem; padding: .2rem .55rem; border-radius: 6px; border: 1px solid var(--border); background: var(--background); color: var(--foreground); cursor: pointer; }',
    '#today-chat-retry[hidden] { display: none; }',
    '#today-chat-list { flex: 1; padding: .75rem 1rem; display: flex; flex-direction: column; gap: .6rem; overflow-y: auto; max-height: 520px; }',
    '.tc-empty { font-size: .88rem; color: var(--muted-foreground); }',
    '.tc-msg { padding: .55rem .75rem; border-radius: 10px; background: var(--muted); overflow-wrap: anywhere; white-space: pre-wrap; font-size: .92rem; }',
    '.tc-msg.tc-owner { align-self: flex-end; background: var(--primary); color: #fff; }',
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
  const title = document.createElement('span');
  title.textContent = 'Assistant';
  const stateWrap = document.createElement('span');
  const stateEl = document.createElement('span');
  stateEl.id = 'today-chat-state';
  const retryBtn = document.createElement('button');
  retryBtn.id = 'today-chat-retry';
  retryBtn.type = 'button';
  retryBtn.textContent = 'Try again';
  retryBtn.hidden = true;
  stateWrap.append(stateEl, document.createTextNode(' '), retryBtn);
  head.append(title, stateWrap);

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

  card.append(head, list, form);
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

  function renderMessages(messages) {
    list.replaceChildren();
    if (!messages || !messages.length) {
      const empty = document.createElement('div');
      empty.className = 'tc-empty';
      empty.textContent = 'No messages yet. Say hello to start.';
      list.append(empty);
      return;
    }
    for (const msg of messages) {
      const box = document.createElement('div');
      box.className = 'tc-msg' + (msg.role === 'owner' ? ' tc-owner' : '');
      const who = document.createElement('div');
      who.className = 'tc-who';
      who.textContent = msg.role === 'owner' ? 'You' : (msg.speaker || 'Assistant');
      const body = document.createElement('div');
      appendSafeText(body, msg.text);
      box.append(who, body);
      list.append(box);
    }
  }

  let lastFailedSend = '';
  let pollTimer = null;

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
    }, working ? WORKING_REFRESH_MS : IDLE_REFRESH_MS);
  }

  async function loadMessages() {
    let working = false;
    try {
      const res = await fetch('api/today/chat/messages', {
        cache: 'no-store',
        credentials: 'same-origin'
      });
      if (!res.ok) {
        const body = await res.json().catch(function () { return {}; });
        stateEl.textContent = (body && body.error) || 'Assistant is not ready yet';
        retryBtn.hidden = false;
        schedulePoll(false);
        return;
      }
      const data = await res.json();
      working = !!data.working;
      stateEl.textContent = working ? 'Assistant is answering…' : (data.status || '');
      retryBtn.hidden = true;
      renderMessages(data.messages || []);
    } catch (e) {
      stateEl.textContent = 'Assistant is not ready yet';
      retryBtn.hidden = false;
    }
    schedulePoll(working);
  }

  async function sendText(text) {
    sendBtn.disabled = true;
    stateEl.textContent = 'Sending…';
    retryBtn.hidden = true;
    try {
      const res = await fetch('api/today/chat/messages', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ text: text })
      });
      if (!res.ok) {
        const body = await res.json().catch(function () { return {}; });
        lastFailedSend = text;
        stateEl.textContent = (body && body.error) || 'Could not send right now';
        retryBtn.hidden = false;
        return;
      }
      lastFailedSend = '';
      input.value = '';
      stateEl.textContent = 'Assistant is answering…';
      await loadMessages();
      schedulePoll(true);
    } catch (e) {
      lastFailedSend = text;
      stateEl.textContent = 'Could not send right now';
      retryBtn.hidden = false;
    } finally {
      sendBtn.disabled = false;
    }
  }

  retryBtn.addEventListener('click', function () {
    if (lastFailedSend) {
      sendText(lastFailedSend);
      return;
    }
    retryBtn.hidden = true;
    stateEl.textContent = 'Checking…';
    loadMessages();
  });

  form.addEventListener('submit', async function (ev) {
    ev.preventDefault();
    const text = input.value.trim();
    if (!text) return;
    await sendText(text);
  });

  loadMessages();
})();
