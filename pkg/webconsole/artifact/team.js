(function () {
  'use strict';

  const statusEl = document.getElementById('team-status');
  const countEl = document.getElementById('team-count');
  const signInEl = document.getElementById('team-signin');
  const addBtn = document.getElementById('team-add-btn');
  const confirmEl = document.getElementById('team-confirm');
  const confirmTextEl = document.getElementById('team-confirm-text');
  const confirmCancelBtn = document.getElementById('team-confirm-cancel');
  const confirmYesBtn = document.getElementById('team-confirm-yes');
  const pickerEl = document.getElementById('team-picker');
  const listEl = document.getElementById('team-list');

  const chainEl = document.getElementById('team-chain');
  const chainRowsEl = document.getElementById('team-chain-rows');
  const membersTitleEl = document.getElementById('team-members-title');
  const numberEl = document.getElementById('team-confirm-number');
  const numberInput = document.getElementById('team-confirm-input');

  let pendingAction = null;
  let openRole = '';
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

  function askConfirm(question, label, action, number) {
    pendingAction = action;
    numberEl.hidden = !number;
    numberInput.value = '';
    numberEl.firstElementChild.textContent = number ? 'Type ' + number + ' to confirm: ' : '';
    confirmTextEl.textContent = question;
    confirmYesBtn.textContent = label;
    confirmEl.hidden = false;
    (number ? numberInput : confirmYesBtn).focus();
    confirmEl.scrollIntoView({ block: 'nearest' });
  }

  confirmCancelBtn?.addEventListener('click', hideConfirm);
  confirmYesBtn?.addEventListener('click', async function () {
    const fn = pendingAction;
    hideConfirm();
    if (fn) await fn();
  });

  async function postAction(path, name, extra) {
    try {
      const res = await fetch(path, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(Object.assign({ name: name }, extra))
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
      openRole = '';
      await loadTeam();
    } catch (e) {
      setStatus('Could not reach the server right now.');
    }
  }

  function node(tag, className, text) {
    const e = document.createElement(tag);
    if (className) e.className = className;
    if (text) e.textContent = text;
    return e;
  }

  // One mark for a member and for a role: a shape and a word, never colour alone.
  const MARKS = { working: ['●', 'Working'], free: ['○', 'Free'], stopped: ['▲', 'Stopped'], limit: ['■', 'Limit reached'] };
  function mark(state, count) {
    const badge = node('span', 'tm-badge');
    const shape = node('span', 'tm-mark', MARKS[state][0]);
    shape.setAttribute('aria-hidden', 'true');
    badge.append(shape, node('span', '', count ? count + ' ' + MARKS[state][1].toLowerCase() : MARKS[state][1]));
    badge.dataset.state = state;
    return badge;
  }

  // One state for a member, the same in the chain and in the list. running is
  // what the chain says: a role can run without a task from the list.
  function stateOf(m, running) {
    if (m && m.stop_state) return m.stop_state === 'limit' ? 'limit' : 'stopped';
    return (m && m.working) || running ? 'working' : 'free';
  }

  function roleTitle(r) {
    switch (r.kind) {
      case 'owner': return 'You';
      case 'assistant': return 'Personal assistant';
      case 'steward': return 'Steward, looks after this computer';
      case 'deputy': return 'Stands in for the steward';
      case 'manager': return 'Manager of Sprint ' + r.sprint + (r.sprint_title ? ': ' + r.sprint_title : '');
      case 'worker': return 'Worker on Sprint ' + r.sprint + (r.task ? ': ' + r.task : '');
      default: return r.role;
    }
  }

  function roleState(r) {
    if (r.kind === 'owner') return '';
    if (!r.name) return 'Nobody has this role.';
    return r.kind === 'assistant' && !r.running ? 'Answers when you write' : ''; // the mark says the rest
  }

  // How far a role stands below the owner, by the roles it reports to.
  function depthOf(r, byRole) {
    let n = 0;
    for (let at = r; at && at.reports_to && n < 8; at = byRole.get(at.reports_to)) n++;
    return n;
  }

  function renderChain(rows, members) {
    chainEl.hidden = membersTitleEl.hidden = !rows.length;
    const byRole = new Map(rows.map(function (r) { return [r.role, r]; }));
    // An open choice keeps its row; a list that arrives late must not close it.
    const open = openRole && [...chainRowsEl.children].find(function (e) { return e.dataset.role === openRole; });
    if (!byRole.has(openRole)) openRole = '';
    chainRowsEl.replaceChildren();
    for (const r of rows) {
      if (open && r.role === openRole) {
        chainRowsEl.append(open);
        continue;
      }
      const row = node('li', 'tm-row');
      row.dataset.role = r.role;
      row.style.setProperty('--depth', depthOf(r, byRole));
      const main = node('div', 'tm-row-main');
      const meta = node('div', 'tm-meta');
      meta.append(node('span', 'tm-role', roleTitle(r)));
      if (r.name) meta.append(node('span', 'tm-name', r.name));
      if (r.kind !== 'owner' && r.name) {
        // Nobody here knows whether a holder outside the team is free.
        if (r.member || r.running) {
          row.dataset.state = stateOf(members.find(function (m) { return r.member && m.name === r.member; }), r.running);
          meta.append(mark(row.dataset.state));
        }
      }
      const state = roleState(r);
      if (state) meta.append(node('span', 'tm-state', state));
      main.append(meta);
      row.append(main);
      if (r.can_change) {
        const change = node('button', 'tm-btn', r.name ? 'Change' : 'Choose');
        change.type = 'button';
        change.setAttribute('aria-label', change.textContent + ': ' + roleTitle(r));
        change.setAttribute('aria-expanded', 'false');
        change.addEventListener('click', function () { openChoices(r, row, change); });
        main.append(change);
      }
      chainRowsEl.append(row);
    }
  }

  function closeChoices() {
    openRole = '';
    for (const e of chainRowsEl.querySelectorAll('.tm-choices')) e.remove();
    for (const e of chainRowsEl.querySelectorAll('[aria-expanded]')) e.setAttribute('aria-expanded', 'false');
  }

  async function openChoices(r, row, change) {
    const again = openRole === r.role;
    hideConfirm();
    closeChoices();
    if (again) return;
    openRole = r.role;
    change.disabled = true;
    try {
      const res = await fetch('api/team/role?role=' + encodeURIComponent(r.role), {
        cache: 'no-store',
        credentials: 'same-origin'
      });
      const data = await res.json().catch(function () { return {}; });
      if (openRole !== r.role) return;
      if (!res.ok) {
        openRole = '';
        setStatus(data.error || 'Could not load the choices right now.');
        return;
      }
      setStatus('');
      change.setAttribute('aria-expanded', 'true');
      const list = node('ul', 'tm-choices');
      for (const o of data.options || []) {
        const item = node('li', 'tm-choice');
        item.dataset.member = o.name;
        const meta = node('div', 'tm-meta');
        meta.append(node('span', 'tm-name', o.label));
        if (o.reason) meta.append(node('span', 'tm-state', o.reason));
        item.append(meta);
        if (!o.reason) {
          const pick = node('button', 'tm-btn primary', 'Choose');
          pick.type = 'button';
          pick.setAttribute('aria-label', 'Choose ' + o.label);
          pick.addEventListener('click', function () { chooseFor(r, o, data.confirm); });
          item.append(pick);
        }
        list.append(item);
      }
      if (!list.children.length) list.append(node('li', 'tm-choice', 'No one is on your team yet. Add a member first.'));
      row.append(list);
    } catch (e) {
      openRole = '';
      setStatus('Could not load the choices right now.');
    } finally {
      change.disabled = false;
    }
  }

  function chooseFor(r, o, number) {
    let question = 'Make ' + o.label + ' your personal assistant?';
    if (r.kind === 'steward') {
      question = 'Make ' + o.label + ' the steward? It starts now and uses its plan while it runs.';
    } else if (r.kind === 'manager') {
      question = 'Make ' + o.label + ' the manager of Sprint ' + r.sprint + '? It starts now and uses its plan while it runs.';
    }
    askConfirm(question, 'Yes, change', function () {
      setStatus('Changing…');
      return postAction('api/team/role', o.name, { role: r.role, confirm: numberInput.value.trim() });
    }, number);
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

  addBtn?.addEventListener('click', function () {
    hideConfirm();
    if (!pickerEl.hidden) {
      pickerEl.hidden = true;
      return;
    }
    renderPicker(lastAddable);
    pickerEl.hidden = false;
  });

  function renderMembers(members, readOnly, chain) {
    listEl.replaceChildren();
    if (!members || !members.length) {
      countEl.hidden = true;
      const empty = document.createElement('div');
      empty.className = 'tm-empty';
      empty.textContent = readOnly ? 'No one is on your team yet.' : 'No one is on your team yet. Click Add a member to get started.';
      listEl.append(empty);
      return;
    }
    // Who works stands first, then who needs a look, then who is free. The sort
    // keeps the order inside each group.
    const count = { working: 0, stopped: 0, limit: 0, free: 0 };
    const order = Object.keys(count);
    const shown = members.map(function (m) {
      const role = chain.find(function (r) { return r.running && r.member === m.name; });
      return { m: m, role: role, stateKey: stateOf(m, !!role) };
    }).sort(function (a, b) { return order.indexOf(a.stateKey) - order.indexOf(b.stateKey); });
    for (const { m, role, stateKey } of shown) {
      count[stateKey]++;
      const card = document.createElement('div');
      card.className = 'tm-card';
      card.dataset.member = m.name;
      card.dataset.state = stateKey;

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
        stateText.textContent = role ? roleTitle(role) : '';
        stateText.hidden = !role; // the mark says the rest
      }
      meta.append(stateText);
      meta.insertBefore(mark(stateKey), stateText);
      if (readOnly && m.sprint) meta.append(document.createTextNode('Sprint #' + m.sprint));
      if (readOnly) {
        card.append(meta);
        listEl.append(card);
        continue;
      }

      const actions = document.createElement('div');
      actions.className = 'tm-actions';
      const who = m.nick || m.name;
      if (m.working) { // a session the team did not start cannot be ended here
        const stopBtn = document.createElement('button');
        stopBtn.type = 'button';
        stopBtn.className = 'tm-btn';
        stopBtn.textContent = m.stop_state ? 'End the work' : 'Stop';
        stopBtn.addEventListener('click', function () {
          if (m.stop_state) {
            const then = stateKey === 'limit' ? ' can start something new when the limit is reset.' : ' can start something new when its app has closed.';
            askConfirm('End the work of ' + who + '? Then ' + who + then, 'Yes, end it', function () {
              return postAction('api/team/stop', m.name);
            });
            return;
          }
          const q = m.sprint ? 'Stop ' + who + ' on Sprint ' + m.sprint + '?' : 'Stop ' + who + '?';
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
    countEl.replaceChildren(...order.filter(function (k) { return count[k]; }).map(function (k) { return mark(k, count[k]); }));
    countEl.hidden = false;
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
          countEl.hidden = true;
          renderChain([], []);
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
        setStatus('Phone codes, app passes, shaping and terminal access stay on your computer.');
      }
      lastAddable = Array.isArray(data.addable) ? data.addable : [];
      renderChain(data.chain || [], data.members || []);
      renderMembers(data.members || [], data.read_only, data.chain || []);
    } catch (e) {
      setStatus('Could not load your team right now.');
    }
  }

  if (listEl?.hasAttribute('data-record')) {
    window.drawTeam = data => {
      if (data?.read_only === true && data.op === 'team') renderMembers(data.members, true, []);
    };
    return;
  }
  loadTeam();
  // Keep the list current, but never under a question or an open choice.
  setInterval(function () {
    if (!document.hidden && confirmEl.hidden && pickerEl.hidden && signInEl.hidden && !openRole) loadTeam();
  }, 15000);
})();
