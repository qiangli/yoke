(function () {
  'use strict';

  const statusEl = document.getElementById('team-status');
  const signInEl = document.getElementById('team-signin');
  const addBtn = document.getElementById('team-add-btn');
  const confirmEl = document.getElementById('team-confirm');
  const confirmTextEl = document.getElementById('team-confirm-text');
  const confirmCancelBtn = document.getElementById('team-confirm-cancel');
  const confirmYesBtn = document.getElementById('team-confirm-yes');
  const pickerEl = document.getElementById('team-picker');
  const listEl = document.getElementById('team-list');

  let pendingAction = null;
  let lastAddable = [];

  function setStatus(text) {
    if (statusEl) statusEl.textContent = text || '';
  }

  function formatSince(raw) {
    if (!raw) return '';
    const d = new Date(raw);
    if (Number.isNaN(d.getTime())) return '';
    const hh = String(d.getHours()).padStart(2, '0');
    const mm = String(d.getMinutes()).padStart(2, '0');
    return hh + ':' + mm;
  }

  function hideConfirm() {
    pendingAction = null;
    if (confirmEl) confirmEl.hidden = true;
  }

  function askConfirm(question, label, action) {
    pendingAction = action;
    confirmTextEl.textContent = question;
    confirmYesBtn.textContent = label;
    confirmEl.hidden = false;
    confirmYesBtn.focus();
  }

  confirmCancelBtn.addEventListener('click', hideConfirm);
  confirmYesBtn.addEventListener('click', async function () {
    const fn = pendingAction;
    hideConfirm();
    if (fn) await fn();
  });

  async function postAction(path, name) {
    try {
      const res = await fetch(path, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: name })
      });
      const data = await res.json().catch(function () { return {}; });
      if (!res.ok) {
        if (data && data.sign_in_required) {
          signInEl.hidden = false;
          addBtn.hidden = true;
        }
        setStatus((data && data.error) || 'Could not finish that right now.');
        return;
      }
      setStatus(data.message || 'Done.');
      pickerEl.hidden = true;
      await loadTeam();
    } catch (e) {
      setStatus('Could not reach the server right now.');
    }
  }

  function renderPicker(addable) {
    pickerEl.replaceChildren();
    const h = document.createElement('h2');
    h.textContent = 'Add a member';
    pickerEl.append(h);
    if (!addable || !addable.length) {
      const p = document.createElement('p');
      p.textContent = 'No other assistant apps are ready to add right now.';
      pickerEl.append(p);
      return;
    }
    for (const c of addable) {
      const row = document.createElement('div');
      row.className = 'tm-card';
      row.dataset.member = c.name;
      const meta = document.createElement('div');
      meta.className = 'tm-meta';
      const nameRow = document.createElement('div');
      nameRow.className = 'tm-name-row';
      const nameEl = document.createElement('span');
      nameEl.className = 'tm-name';
      nameEl.textContent = c.label || c.nick || c.name;
      nameRow.append(nameEl);
      meta.append(nameRow);

      const choose = document.createElement('button');
      choose.type = 'button';
      choose.className = 'tm-btn primary';
      choose.textContent = 'Add';
      choose.addEventListener('click', function () {
        const who = c.nick || c.name;
        askConfirm('Add ' + who + ' to your team?', 'Yes, add', function () {
          return postAction('api/team/add', c.name);
        });
      });

      row.append(meta, choose);
      pickerEl.append(row);
    }
  }

  addBtn.addEventListener('click', function () {
    hideConfirm();
    if (!pickerEl.hidden) {
      pickerEl.hidden = true;
      return;
    }
    renderPicker(lastAddable);
    pickerEl.hidden = false;
  });

  function renderMembers(members, readOnly) {
    listEl.replaceChildren();
    if (!members || !members.length) {
      const empty = document.createElement('div');
      empty.className = 'tm-empty';
      empty.textContent = readOnly ? 'No one is on your team yet.' : 'No one is on your team yet. Click Add a member to get started.';
      listEl.append(empty);
      return;
    }
    for (const m of members) {
      const card = document.createElement('div');
      card.className = 'tm-card';
      card.dataset.member = m.name;

      const meta = document.createElement('div');
      meta.className = 'tm-meta';
      const nameRow = document.createElement('div');
      nameRow.className = 'tm-name-row';
      const nameEl = document.createElement('span');
      nameEl.className = 'tm-name';
      nameEl.textContent = m.label || m.nick || m.name;
      nameRow.append(nameEl);
      if (m.app && !m.label) {
        const appEl = document.createElement('span');
        appEl.className = 'tm-app';
        appEl.textContent = m.app;
        nameRow.append(appEl);
      }
      meta.append(nameRow);

      const stateText = document.createElement('div');
      stateText.className = 'tm-state';
      if (m.stop_state === 'limit') {
        const until = formatSince(m.stop_reset);
        stateText.textContent = until
          ? "Stopped: the plan's limit is used up until " + until
          : "Stopped: the plan's limit is used up (reset time unknown)";
      } else if (m.stop_state) {
        stateText.textContent = 'Stopped: ' + (m.stop_reason || 'it ran into a problem');
      } else if (m.working) {
        const taskPart = m.task ? m.task : 'a task';
        const sincePart = formatSince(m.since);
        stateText.textContent = sincePart
          ? 'Working on: ' + taskPart + ', since ' + sincePart
          : 'Working on: ' + taskPart;
      } else {
        stateText.textContent = 'Free';
      }
      meta.append(stateText);
      if (readOnly) {
        card.append(meta);
        listEl.append(card);
        continue;
      }

      const actions = document.createElement('div');
      actions.className = 'tm-actions';
      const who = m.nick || m.name;
      if (m.working || m.stop_state) {
        const stopBtn = document.createElement('button');
        stopBtn.type = 'button';
        stopBtn.className = 'tm-btn';
        stopBtn.textContent = 'Stop';
        stopBtn.addEventListener('click', function () {
          // Addition G: name the sprint only when the member has one.
          const sprintMatch = m.task && String(m.task).match(/Sprint\s+(\d+)/i);
          const q = sprintMatch
            ? 'Stop ' + who + ' on Sprint ' + sprintMatch[1] + '?'
            : 'Stop ' + who + '?';
          askConfirm(q, 'Yes, stop', function () {
            return postAction('api/team/stop', m.name);
          });
        });
        actions.append(stopBtn);
      }
      const removeBtn = document.createElement('button');
      removeBtn.type = 'button';
      removeBtn.className = 'tm-btn';
      removeBtn.textContent = 'Remove';
      removeBtn.addEventListener('click', function () {
        askConfirm('Remove ' + who + ' from your team?', 'Yes, remove', function () {
          return postAction('api/team/remove', m.name);
        });
      });
      actions.append(removeBtn);

      card.append(meta, actions);
      listEl.append(card);
    }
  }

  async function loadTeam() {
    try {
      const res = await fetch('api/team', {
        cache: 'no-store',
        credentials: 'same-origin'
      });
      if (!res.ok) {
        const data = await res.json().catch(function () { return {}; });
        if (data && data.sign_in_required) {
          signInEl.hidden = false;
          addBtn.hidden = true;
          setStatus('Sign in to see and manage your team.');
          listEl.replaceChildren();
          return;
        }
        setStatus((data && data.error) || 'Could not load your team right now.');
        return;
      }
      const data = await res.json();
      signInEl.hidden = true;
      addBtn.hidden = !!data.read_only;
      if (data.read_only) {
        setStatus('This phone can only view your team. Make a new code with Team checked to add, start, stop or remove members.');
      } else if (data.can_manage) {
        setStatus('Other settings (terminal, passes, approvals, folders) stay on your computer.');
      }
      lastAddable = Array.isArray(data.addable) ? data.addable : [];
      renderMembers(data.members || [], data.read_only);
    } catch (e) {
      setStatus('Could not load your team right now.');
    }
  }

  loadTeam();
  // Keep the list current, but never under a question or an open choice.
  setInterval(function () {
    if (!document.hidden && confirmEl.hidden && pickerEl.hidden && signInEl.hidden) loadTeam();
  }, 15000);
})();
