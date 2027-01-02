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

  // "Show private": the Sprint page's switch, remembered in this browser.
  // Off, the server leaves private sprints and members' work out of the record.
  const SHOW_PRIVATE_STORE = 'bashy.showPrivate';
  function showPrivate() {
    try { return localStorage.getItem(SHOW_PRIVATE_STORE) !== '0'; } catch (_) { return true; }
  }
  const privateBox = document.getElementById('team-private-box');
  if (privateBox) {
    privateBox.checked = showPrivate();
    privateBox.addEventListener('change', function () {
      try { localStorage.setItem(SHOW_PRIVATE_STORE, privateBox.checked ? '1' : '0'); } catch (_) {}
      location.reload();
    });
  }

  let pendingAction = null;
  let openRole = '';
  let lastAddable = [];
  let lastMembers = [];
  let drawLists = function () {}; // both lists again from the last answer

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

  // When the work in hand began, or 0 when nobody knows.
  function startOf(m) {
    if (m.state === 'free' || m.state === 'unknown') return 0;
    return m.working && m.since && new Date(m.since).getTime() || 0;
  }
  function workedText(m) {
    if (!startOf(m)) return '';
    const minutes = Math.max(0, Math.floor((Date.now() - startOf(m)) / 60000));
    const h = Math.floor(minutes / 60);
    if (h >= 24) return Math.floor(h / 24) + ' d ' + h % 24 + ' h';
    return h ? h + ' h ' + minutes % 60 + ' min' : minutes + ' min';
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
      setStatus(res.status === 202 ? '' : data.message || 'Done.');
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

  // Shown through dhnt.io the page has no shared parts. The same record in plain
  // words stands in: role, level and where the level comes from.
  const badge = (b, how) => window.bashyBoard?.agentBadge(b, { short: true, ...how }) ??
    node('small', 'tm-state', [b.role_word, b.level ? b.level_text + ' ' + b.how : b.level_word].filter(Boolean).join(' · '));
  // One line says who it is: the name, the marks and what the agent does now.
  function nameLine(name, b, how) {
    const line = node('div', 'tm-who');
    line.append(name);
    if (b) line.append(badge(b, how));
    return line;
  }
  const agentName = (b, label) => window.bashyBoard?.agentName(b, label) ?? (b ? [b.name, b.about].filter(Boolean).join(' · ') : label);

  // One mark for a member and for a role: a shape and a word, never colour alone.
  const MARKS = { waiting_owner: ['?', 'Waits for you'], quiet: ['!', 'Quiet too long'],
    waiting_member: ['◷', 'Waits for another member'], unknown: ['–', 'Unknown'], working: ['●', 'Working'], idle: ['○', 'Idle'], free: ['○', 'Free'], stopped: ['▲', 'Stopped'], limit: ['■', 'Limit reached'] };
  function mark(state, count, word) {
    const badge = node('span', 'tm-badge');
    const shape = node('span', 'tm-mark', MARKS[state][0]);
    shape.setAttribute('aria-hidden', 'true');
    word = word || (count ? count + ' ' + MARKS[state][1].toLowerCase() : MARKS[state][1]);
    badge.append(shape, node('span', '', word));
    badge.dataset.state = state;
    return badge;
  }

  // One state for a member, the same in the chain and in the list. running is
  // what the chain says: a role can run without a task from the list.
  function stateOf(m, running) {
    if (m?.state && m.state !== 'stopped' && Object.hasOwn(MARKS, m.state)) return m.state;
    if (m && m.stop_state) return m.stop_state === 'limit' ? 'limit' : 'stopped';
    return m?.working ? 'working' : running ? 'idle' : 'free';
  }

  // Host roles have standing work even without a sprint assignment.
  const hostDuties = {
    assistant: {label: 'Personal assistant', task: 'Handles your requests and reports progress.'},
    steward: {label: 'Steward', task: 'Coordinates sprint managers, checks progress and resolves blockers.'}
  };

  function hostDuty(m, chain) {
    if (!m?.name) return;
    const seat = (chain || []).find(r => r.member === m.name && Object.hasOwn(hostDuties, r.kind));
    return seat && hostDuties[seat.kind];
  }

  function taskText(m, chain) {
    const task = (m?.task || '').trim();
    const raw = !task || /^task unknown$/i.test(task) || /^\d{8}-\d{6}(?:\.\d+)?$/.test(task) || /^sprint-\d+-manager$/i.test(task);
    const duty = hostDuty(m, chain);
    if (!raw && !(duty && /^no task (given|taken)$/i.test(task))) return task;
    const manager = (chain || []).find(r => r.kind === 'manager' && r.member === m?.name && (!m.sprint || r.sprint === m.sprint));
    if (manager) return 'Manages Sprint ' + manager.sprint;
    const goal = (m?.goal || '').trim();
    return goal ? goal.split(/\r?\n/)[0] : duty?.task || 'No task given';
  }

  function roleTitle(r) {
    switch (r.kind) {
      case 'owner': return 'You';
      case 'assistant': return 'Personal assistant';
      case 'steward': return 'Steward, looks after this computer';
      case 'deputy': return 'Stands in for the steward';
      case 'manager': return 'Manager of Sprint ' + r.sprint + (r.sprint_title ? ': ' + r.sprint_title : '') +
        (r.column ? ' · ' + r.column : '') + (r.manager_status ? ' · manager ' + r.manager_status : '');
      case 'worker': return (r.sprint ? 'Worker on Sprint ' + r.sprint : 'Team member') + (r.task ? ': ' + taskText(r, []) : '');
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

  function details(meta, m, showTask, chain) {
    if (!m?.working || !m.state) return;
    if (m.state === 'free' && m.free_since) {
      meta.append(node('span', 'tm-state', 'Free since ' + (formatSince(m.free_since) || 'unknown')));
      return;
    }
    if (m.state === 'unknown') return;
    if (showTask) meta.append(node('span', 'tm-state', taskText(m, chain)));
    const when = formatSince(m.since) || 'unknown';
    const last = formatSince(m.last_output) || 'unknown';
    meta.append(node('span', 'tm-state', 'Since ' + when + (m.window ?
      ' · Last output ' + last : '')));
    if (m.one_shot) meta.append(node('span', 'tm-state', 'Background work · takes no messages'));
  }

  function chatLink(m) {
    return window.bashyChatLink(m, lastMembers, () => {
      sessionStorage.setItem('team.view', selected);
    });
  }

  const STATES = ['waiting_owner', 'quiet', 'working', 'waiting_member', 'stopped', 'limit', 'idle', 'free', 'unknown'];
  const sortEl = document.getElementById('team-sort-by');
  try { if (sortEl) sortEl.value = localStorage.getItem('team.sort') || ''; } catch {}
  if (sortEl && sortEl.selectedIndex < 0) sortEl.value = '';

  // The rows in the chosen order: groups of {title, rows}. By state is the
  // order the page always had, and it also orders the rows inside a group.
  function arrange(rows, chain) {
    const by = sortEl?.value || '';
    if (!by) return [{ rows: rows }];
    const state = (a, b) => STATES.indexOf(a.stateKey) - STATES.indexOf(b.stateKey);
    if (by === 'time') {
      return [{ rows: [...rows].sort((a, b) => !startOf(a.m) - !startOf(b.m) || startOf(a.m) - startOf(b.m) || state(a, b)) }];
    }
    const keyOf = { vendor: r => r.m.app || '', band: r => r.m.band || 0, sprint: r => r.m.sprint || 0 }[by];
    const titleOf = {
      vendor: k => k || 'Vendor unknown',
      band: k => k ? 'Band ' + k : 'No band',
      sprint: k => {
        if (!k) return 'No sprint';
        const title = chain.find(r => r.kind === 'manager' && r.sprint === k)?.sprint_title;
        return 'Sprint #' + k + (title ? ': ' + title : '');
      }
    }[by];
    const groups = new Map();
    for (const r of rows) {
      const k = keyOf(r);
      if (!groups.has(k)) groups.set(k, []);
      groups.get(k).push(r);
    }
    // Names from A to Z, numbers from the highest; the unknown stands last.
    const keys = [...groups.keys()].sort((a, b) => !a - !b || (by === 'vendor' ? a.localeCompare(b) : b - a));
    const story = (a, b) => by === 'sprint' ? !a.m.todo - !b.m.todo ||
      String(a.m.todo || '').localeCompare(String(b.m.todo || ''), undefined, { numeric: true }) : 0;
    return keys.map(k => ({ title: titleOf(k), rows: groups.get(k).sort((a, b) => story(a, b) || state(a, b)) }));
  }
  function groupTitle(g) {
    const h = node('h3', 'tm-group', g.title);
    h.append(node('small', '', String(g.rows.length)));
    return h;
  }

  const views = document.getElementById('team-views');
  // The rows show marks only; what they mean stands once at the top.
  const legend = document.getElementById('team-legend');
  if (window.bashyBoard) legend.append(window.bashyBoard.badgeLegend());
  const work = document.getElementById('team-work');
  const workRows = document.getElementById('team-work-rows');
  const workRolesBtn = document.querySelector('#team-work .tm-change-roles');
  const membersRolesBtn = document.getElementById('team-members-roles');
  let canChangeRoles = false;
  let selected = '';
  function switchView(value) {
    selected = value;
    for (const b of views.querySelectorAll('[data-view]')) b.setAttribute('aria-pressed', String(b.dataset.view === value));
    chainEl.hidden = value !== 'chain';
    work.hidden = value !== 'work';
    membersTitleEl.hidden = listEl.hidden = value !== 'members';
    if (workRolesBtn) workRolesBtn.hidden = !canChangeRoles;
    if (membersRolesBtn) membersRolesBtn.hidden = value !== 'members' || !canChangeRoles;
    sortEl.parentElement.hidden = value === 'chain'; // the tree has its own order
    if (value !== 'members') pickerEl.hidden = true;
    if (value !== 'chain') closeChoices();
    hideConfirm();
  }
  // A quiet member waits for the one who started it, while that one runs. A
  // question may be one only the person can answer, so it names nobody.
  function heldWord(m, members, stateKey) {
    if ((stateKey !== 'quiet' && stateKey !== 'waiting_owner') || !m.starter) return '';
    const starter = members.find(function (x) { return x.name === m.starter; });
    if (!starter || !starter.working) return '';
    return stateKey === 'quiet' ? 'Quiet, ' + (starter.nick || starter.name) + ' looks after it' : 'Waits for an answer';
  }

  function renderWork(members, chain) {
    const header = node('div','tm-work');
    for (const title of ['State','Member','Sprint','Task','Since','Chat']) header.append(node('span','',title));
    workRows.replaceChildren(header);
    const drawRow = m => {
      const row = node('div','tm-work');
      row.dataset.state = stateOf(m);
      row.dataset.key = 'work:' + m.name;
      const name = node('div');
      name.append(nameLine(node('strong','',m.nick || m.name), m.badge));
      if (m.sessions > 1) name.append(node('small','',m.sessions + ' sessions'));
      const since = node('span','tm-since',formatSince(row.dataset.state === 'free' && m.free_since ? m.free_since : m.since) || (m.working && row.dataset.state !== 'free' ? 'Unknown' : '—'));
      if (row.dataset.state === 'free' && m.free_since) {
        since.append(node('small','', 'Free since ' + (formatSince(m.free_since) || 'unknown')));
      } else {
        if (workedText(m)) since.append(node('small','', workedText(m) + ' so far'));
        if (m.working && row.dataset.state !== 'unknown') since.append(node('small','', 'Last output ' + (formatSince(m.last_output) || 'unknown')));
      }
      const duty = hostDuty(m, chain);
      const scope = m.sprint ? 'Sprint #' + m.sprint : duty?.label || (m.working ? 'Sprint unknown' : '—');
      const task = node('span','',m.working || duty ? taskText(m, chain) : '—');
      if (m.todo) task.append(node('small','','Todo #' + m.todo));
      row.append(mark(row.dataset.state, 0, heldWord(m, members, row.dataset.state)), name, node('span','',scope), task, since);
      const chat = chatLink(m);
      if (chat) row.append(chat);
      workRows.append(row);
    };
    for (const g of arrange(members.map(m => ({ m: m, stateKey: stateOf(m) })), chain)) {
      if (g.title) workRows.append(groupTitle(g));
      for (const r of g.rows) drawRow(r.m);
    }
    if (!members.length) workRows.append(node('p','tm-empty','No team members yet.'));
  }

  function renderChain(rows, members) {
    chainEl.hidden = membersTitleEl.hidden = !rows.length;
    const byRole = new Map(rows.map(function (r) { return [r.role, r]; }));
    // An open choice keeps its row; a list that arrives late must not close it.
    const open = openRole && [...chainRowsEl.children].find(function (e) { return e.dataset.role === openRole || e.querySelector('[data-role-entry="' + CSS.escape(openRole) + '"]'); });
    if (!byRole.has(openRole)) openRole = '';
    chainRowsEl.replaceChildren();
    // Keep a starter and its descendants together even when names sort
    // in the opposite order. A broken parent or cycle cannot hide a row.
    const ordered = new Set();
    function visit(r) {
      if (ordered.has(r)) return;
      ordered.add(r);
      for (const child of rows) if (child.reports_to === r.role) visit(child);
    }
    for (const r of rows) if (!byRole.has(r.reports_to)) visit(r);
    rows.forEach(visit);
    const groups = [];
    const byMember = new Map();
    for (const r of ordered) {
      const key = r.kind !== 'owner' && r.member ? r.member : '';
      let roles = key && byMember.get(key);
      if (!roles) {
        roles = [];
        groups.push(roles);
        if (key) byMember.set(key, roles);
      }
      roles.push(r);
    }
    for (const roles of groups) {
      if (open && roles.some(r => r.role === openRole)) {
        chainRowsEl.append(open);
        continue;
      }
      const row = node('li', 'tm-row');
      chainRowsEl.append(row);
      for (const r of roles) {
        if (!row.dataset.role) {
          row.dataset.role = r.role;
          row.dataset.key = 'role:' + r.role + ':' + (r.member || r.name);
          row.style.setProperty('--depth', depthOf(r, byRole));
        }
        const main = node('div', 'tm-row-main');
        main.dataset.roleEntry = r.role;
        const meta = node('div', 'tm-meta');
        if (roles.length === 1) meta.append(node('span', 'tm-role', roleTitle(r)));
        const line = (roles.length === 1 || r === roles[0]) && r.name ? nameLine(node('span', 'tm-name', agentName(r.badge, r.name)), r.badge, { word: false }) : null;
        if (line) meta.append(line);
        if ((roles.length === 1 || r === roles[0]) && r.badge?.note) meta.append(node('span', 'tm-state', r.badge.note));
        if ((roles.length === 1 || r === roles[0]) && r.kind !== 'owner' && r.name) {
          // Nobody here knows whether a holder outside the team is free.
          if (r.member || r.running) {
            row.dataset.state = stateOf(members.find(function (m) { return r.member && m.name === r.member; }), r.running);
            line.append(mark(row.dataset.state));
            details(meta, members.find(m => m.name === r.member), roles.length > 1 || !r.task && !r.sprint_title, rows);
          }
        }
        const state = roleState(r);
        if (state && (roles.length === 1 || r === roles[0])) meta.append(node('span', 'tm-state', state));
        if (r.kind === 'steward' && !r.name && !r.can_change) {
          meta.append(node('span', 'tm-state', 'Change this on your computer.'));
        }
        main.append(meta);
        const member = members.find(m => m.name === r.member);
        if (member && r === roles[0] && member.sessions > 1) meta.append(node('span', 'tm-state', member.sessions + ' sessions'));
        const chat = member && (roles.length === 1 || r === roles[0]) ? chatLink(member) : null;
        if (chat) main.append(chat);
        if (roles.length === 1 || r === roles[0]) row.append(main);
        const seat = roles.length === 1 ? main : node('div', 'tm-row-main');
        if (roles.length > 1) { seat.dataset.roleEntry = r.role; seat.append(node('span', 'tm-role', roleTitle(r))); row.append(seat); }
        if (r.can_change) {
          const change = node('button', 'tm-btn', r.name ? 'Change' : 'Choose');
          change.type = 'button';
          change.setAttribute('aria-label', change.textContent + ': ' + roleTitle(r));
          change.setAttribute('aria-expanded', 'false');
          change.addEventListener('click', function () { openChoices(r, row, change); });
          seat.append(change);
        }
      }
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
        item.dataset.key = 'option:' + o.name;
        const meta = node('div', 'tm-meta');
        meta.append(nameLine(node('span', 'tm-name', agentName(o.badge, o.label)), o.badge));
        if (o.reason) meta.append(node('span', 'tm-state', o.reason));
        else if (o.warning) meta.append(node('span', 'tm-state', o.warning));
        item.append(meta);
        if (!o.reason) {
          const pick = node('button', 'tm-btn primary', 'Choose');
          pick.type = 'button';
          pick.setAttribute('aria-label', 'Choose ' + o.label);
          pick.addEventListener('click', function () { chooseFor(r, o, o.reuse ? '' : data.confirm); });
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
    if (o.warning) question = o.warning + ' ' + question;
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
      row.dataset.key = 'add:' + c.name;
      const meta = document.createElement('div');
      meta.className = 'tm-meta';
      const nameRow = document.createElement('div');
      nameRow.className = 'tm-name-row';
      const nameEl = document.createElement('span');
      nameEl.className = 'tm-name';
      nameEl.textContent = agentName(c.badge, c.label || c.nick || c.name);
      nameRow.append(nameEl);
      meta.append(nameLine(nameRow, c.badge));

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
    const order = STATES;
    const count = Object.fromEntries(order.map(function (k) { return [k, 0]; }));
    const groups = new Map();
    for (const m of members) {
      const key = m.agent_key || m.name;
      if (!groups.has(key)) groups.set(key, []);
      groups.get(key).push(m);
    }
    const shown = [...groups.values()].map(function (entries) {
      entries.sort(function (a, b) {
        const aTime = Date.parse(a.since), bTime = Date.parse(b.since);
        return (Number.isFinite(aTime) ? aTime : Infinity) - (Number.isFinite(bTime) ? bTime : Infinity) || 0;
      });
      const m = entries[0];
      const role = chain.find(function (r) { return r.running && r.member === m.name; });
      return { m: m, entries: entries, role: role, stateKey: stateOf(m, !!role) };
    }).sort(function (a, b) { return order.indexOf(a.stateKey) - order.indexOf(b.stateKey); });
    for (const g of arrange(shown, chain)) {
      if (g.title) listEl.append(groupTitle(g));
      for (const r of g.rows) drawCard(r);
    }
    function drawCard({ m, entries, role, stateKey }) {
      count[stateKey]++;
      const card = document.createElement('div');
      card.className = 'tm-card';
      card.dataset.member = m.name;
      card.dataset.key = 'member:' + m.name;
      card.dataset.state = stateKey;

      const meta = document.createElement('div');
      meta.className = 'tm-meta';
      const nameRow = document.createElement('div');
      nameRow.className = 'tm-name-row';
      const nameEl = document.createElement('span');
      nameEl.className = 'tm-name';
      nameEl.textContent = agentName(m.badge, m.label || m.nick || m.name);
      nameRow.append(nameEl);
      if (m.app && !m.label && !m.badge) {
        const appEl = document.createElement('span');
        appEl.className = 'tm-app';
        appEl.textContent = m.app;
        nameRow.append(appEl);
      }
      const line = nameLine(nameRow, m.badge);
      line.append(mark(stateKey));
      meta.append(line);

      const stateText = document.createElement('div');
      stateText.className = 'tm-state';
      const duty = hostDuty(m, chain);
      if (stateKey === 'free' && m.free_since) {
        stateText.textContent = 'Free since ' + (formatSince(m.free_since) || 'unknown');
      } else if (stateKey === 'unknown') {
        stateText.textContent = 'Activity unknown';
      } else if (duty && !m.stop_state && m.state !== 'stopped' && taskText(m, chain) === duty.task) {
        stateText.textContent = [m.sprint && 'Sprint #' + m.sprint, duty.task].filter(Boolean).join(' · ');
      } else if (m.state && m.working && m.state !== 'stopped') {
        stateText.textContent = [m.sprint && 'Sprint #' + m.sprint, (m.state === 'working' ? 'Working on: ' : '') + taskText(m, chain)].filter(Boolean).join(' · ');

      } else if (m.stop_state === 'limit') {
        const until = formatSince(m.stop_reset);
        stateText.textContent = until
          ? "Stopped: the plan's limit is used up until " + until
          : "Stopped: the plan's limit is used up (reset time unknown)";
      } else if (m.stop_state) {
        stateText.textContent = 'Stopped: ' + (m.stop_reason || 'it ran into a problem');
      } else if (m.working) {
        const taskPart = taskText(m, chain);
        const sincePart = formatSince(m.since);
        stateText.textContent = sincePart
          ? 'Working on: ' + taskPart + ', since ' + sincePart
          : 'Working on: ' + taskPart;
      } else {
        stateText.textContent = role ? roleTitle(role) : '';
        stateText.hidden = !role; // the mark says the rest
      }
      if (readOnly && m.since) meta.append(node('span','tm-state','Since ' + (formatSince(m.since) || 'unknown')));
      meta.append(stateText);
      const sessions = Math.max(entries.length, ...entries.map(e => e.sessions || 0));
      if (sessions > 1) meta.append(node('span', 'tm-state', sessions + ' sessions'));
      if (entries.length > 1 || sessions > 1) {
        for (const entry of entries.slice(1)) {
          meta.append(node('span', 'tm-state', taskText(entry, chain)));
        }
        for (const seat of chain.filter(r => entries.some(e => e.name === r.member))) {
          const boss = chain.find(r => r.role === seat.reports_to);
          meta.append(node('span', 'tm-state', roleTitle(seat) + (boss ? ' · Reports to ' + (boss.name || roleTitle(boss)) : '')));
        }
      }

      if (workedText(m)) meta.append(node('span', 'tm-state', 'Worked ' + workedText(m) + ' so far'));
      if (readOnly && m.sprint && !m.state) meta.append(document.createTextNode('Sprint #' + m.sprint));
      if (readOnly) {
        card.append(meta);
        listEl.append(card);
        return;
      }

      const actions = document.createElement('div');
      actions.className = 'tm-actions';
      const who = m.nick || m.name;
      if (m.leased ?? m.working) {
        const stopBtn = document.createElement('button');
        stopBtn.type = 'button';
        stopBtn.className = 'tm-btn';
        stopBtn.textContent = m.stop_state ? 'End the work' : m.actions ? 'End assignment' : 'Stop';
        stopBtn.addEventListener('click', function () {
          if (m.stop_state) {
            const then = stateKey === 'limit' ? ' can start something new when the limit is reset.' : ' can start something new when its app has closed.';
            askConfirm('End the work of ' + who + '? Then ' + who + then, 'Yes, end it', function () {
              return postAction('api/team/stop', m.name);
            });
            return;
          }
          const stopSprint = m.stop_sprint ?? m.sprint;
          const q = stopSprint ? 'Stop ' + who + ' on Sprint ' + stopSprint + '?' : 'Stop ' + who + '?';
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
      if (!m.pending) actions.append(removeBtn);
      if (m.progress) {
        const progress = node('span','tm-state',m.progress);
        progress.setAttribute('role','status');
        meta.append(progress);
      }
      for (const action of m.actions || []) {
        const label = {status:'Status', start:'Start', stop:'Stop', restart:'Restart', pause:'Pause', resume:'Resume'}[action];
        if (!label) continue;
        const button = node('button', 'tm-btn', label);
        button.type = 'button';
        const run = () => postAction('api/team/action', m.name, {action});
        button.addEventListener('click', () => {
          if (action === 'status') return run();
          askConfirm(label + ' ' + who + '?', 'Yes, ' + action, run);
        });
        actions.append(button);
        const group = m.groups && m.groups[action];
        if (group) {
          const together = node('button', 'tm-btn', label + ' with team');
          together.type = 'button';
          together.addEventListener('click', () => askConfirm(group.question, 'Yes, ' + action,
            () => postAction('api/team/action', m.name, {action, group})));
          actions.append(together);
        }
      }

      card.append(meta, actions);
      listEl.append(card);
    }
    countEl.replaceChildren(...order.filter(function (k) { return count[k]; }).map(function (k) { return mark(k, count[k]); }));
    countEl.hidden = false;
  }

  async function loadTeam() {
    try {
      const res = await fetch(showPrivate() ? 'api/team' : 'api/team?public_only=1', {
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
          workRows.replaceChildren();
          views.hidden = work.hidden = legend.hidden = true;
          canChangeRoles = false;
          if (workRolesBtn) workRolesBtn.hidden = true;
          if (membersRolesBtn) membersRolesBtn.hidden = true;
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
      lastMembers = data.members || [];
      canChangeRoles = (data.chain || []).some(r => r.can_change);
      renderChain(data.chain || [], lastMembers);
      const members = data.members || [];
      drawLists = function () {
        renderMembers(members.filter(m => !m.outside), data.read_only, data.chain || []);
        renderWork(members, data.chain || []);
      };
      drawLists();
      views.hidden = false;
      legend.hidden = !legend.firstChild;
      if (!selected) {
        try { selected = sessionStorage.getItem('team.view'); sessionStorage.removeItem('team.view'); } catch {}
      }
      if (!selected) {
        const active = members.some(m => ['working', 'waiting_owner', 'waiting_member', 'quiet'].includes(stateOf(m)));
        selected = active ? 'work' : 'members';
      }
      switchView(selected);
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
  for (const b of document.querySelectorAll('.tm-change-roles')) b.onclick = () => { switchView('chain'); scrollTo(0, 0); }; // the tabs stay in sight
  for (const b of views.querySelectorAll('[data-view]')) b.onclick = () => switchView(b.dataset.view);
  sortEl.onchange = () => {
    try { localStorage.setItem('team.sort', sortEl.value); } catch {}
    drawLists(); // an open question names its member and stays
  };
  addBtn.addEventListener('click', () => { if (selected !== 'members') switchView('members'); }, true);
  loadTeam();
  // Keep the list current, but never under a question or an open choice.
  setInterval(function () {
    if (!document.hidden && confirmEl.hidden && pickerEl.hidden && signInEl.hidden && !openRole) loadTeam();
  }, 15000);
})();
