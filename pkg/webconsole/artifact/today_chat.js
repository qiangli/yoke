(function () {
  'use strict';

  const slot = document.getElementById('today-chat-slot');
  if (!slot) return;

  const style = document.createElement('style');
  style.textContent = [
    '#today-chat-card { border: 1px solid var(--border); border-radius: 12px; background: var(--card); display: flex; flex-direction: column; min-height: 420px; }',
    '#today-chat-head { padding: .75rem 1rem; border-bottom: 1px solid var(--border); font-weight: 600; display: flex; justify-content: space-between; align-items: center; }',
    '#today-chat-state { font-size: .8rem; font-weight: 400; color: var(--muted-foreground); }',
    '#today-chat-list { flex: 1; padding: .75rem 1rem; display: flex; flex-direction: column; gap: .6rem; overflow-y: auto; max-height: 520px; }',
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
  const stateEl = document.createElement('span');
  stateEl.id = 'today-chat-state';
  head.append(title, stateEl);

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
      empty.id = 'today-chat-state';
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

  async function loadMessages() {
    try {
      const res = await fetch('api/today/chat/messages', {
        cache: 'no-store',
        credentials: 'same-origin'
      });
      if (!res.ok) {
        stateEl.textContent = 'Assistant is not ready yet';
        return;
      }
      const data = await res.json();
      stateEl.textContent = data.status || '';
      renderMessages(data.messages || []);
    } catch (e) {
      stateEl.textContent = 'Assistant is not ready yet';
    }
  }

  form.addEventListener('submit', async function (ev) {
    ev.preventDefault();
    const text = input.value.trim();
    if (!text) return;
    sendBtn.disabled = true;
    stateEl.textContent = 'Sending…';
    try {
      const res = await fetch('api/today/chat/messages', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ text: text })
      });
      if (!res.ok) {
        stateEl.textContent = 'Could not send right now';
        return;
      }
      input.value = '';
      await loadMessages();
    } catch (e) {
      stateEl.textContent = 'Could not send right now';
    } finally {
      sendBtn.disabled = false;
    }
  });

  loadMessages();
})();
