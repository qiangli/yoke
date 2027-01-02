(function () {
  'use strict';
  const slot = document.getElementById('today-chat-slot');
  if (!slot) return;

  function el(tag, attrs = {}, ...children) {
    const node = document.createElement(tag);
    for (const [key, value] of Object.entries(attrs)) node.setAttribute(key, value);
    node.append(...children);
    return node;
  }
  const button = (id, text) => el('button', {
    type: 'button',
    id: 'today-chat-' + id
  }, text);
  function svgIcon(...paths) {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    for (const [key, value] of Object.entries({
      viewBox: '0 0 24 24',
      fill: 'none',
      stroke: 'currentColor',
      'stroke-width': '1.9',
      'stroke-linecap': 'round',
      'stroke-linejoin': 'round',
      'aria-hidden': 'true'
    })) svg.setAttribute(key, value);
    for (const d of paths) {
      const p = document.createElementNS(ns, 'path');
      p.setAttribute('d', d);
      svg.append(p);
    }
    return svg;
  }
  document.head.append(el('style', {}, `
  #today-chat-card {position:relative;display:flex;flex-direction:column;height:var(--tc-height,clamp(440px,calc(100dvh - 14rem),1100px));min-height:0;background:var(--card);border:1px solid var(--border);border-radius:14px;font-size:15px;line-height:1.45;color:var(--foreground)}
  #today-chat-card [hidden]{display:none}
  #today-chat-card button,#today-chat-card select,#today-chat-input{font:inherit;color:inherit;background:transparent;border:none}
  #today-chat-card button {cursor:pointer;padding:7px;border-radius:8px}
  #today-chat-card button:hover {background:var(--muted)}
  #today-chat-card button:disabled{opacity:.6;cursor:wait}
  #today-chat-head {display:flex;align-items:center;flex:none;box-sizing:border-box;height:45px;padding:0 8px 0 16px;gap:8px;border-bottom:1px solid var(--border)}
  .tc-title {font:inherit;font-size:15px;font-weight:650;line-height:1.3;color:inherit}
  #today-chat-to {display:flex;flex-wrap:wrap;flex:none;gap:8px;padding:12px 16px 0}
  #today-chat-to label {display:flex;align-items:center;gap:8px;font-size:14px;color:var(--muted-foreground);max-width:100%}
  #today-chat-card #today-chat-computer {border:1px solid var(--border);border-radius:8px;padding:6px;min-width:0;color:var(--foreground);background:var(--card)}
  #today-chat-card #today-chat-agent {display:flex;min-width:0;align-items:center;gap:10px;text-align:left;flex:1 1 14rem;border:1px solid var(--border);border-radius:10px;padding:7px 12px;min-height:38px}
  #today-chat-card #today-chat-agent[aria-expanded=true] {border-color:var(--primary)}
  #today-chat-card .tc-switch {border:1px solid var(--border);padding:5px 9px;font-size:14px}
  #today-chat-card .tc-switch:disabled {cursor:help}
  #today-chat-card .tc-tabs {display:flex;gap:2px;margin:0 auto 0 0;padding:2px;border:1px solid var(--border);border-radius:9px}
  #today-chat-card .tc-tabs button {padding:4px 11px;border-radius:7px;font-size:15px;font-weight:650;line-height:1.3;color:var(--muted-foreground)}
  #today-chat-card .tc-tabs button[aria-pressed=true] {background:var(--muted);color:var(--foreground)}
  #today-chat-card .tc-tabs button:disabled {cursor:help}
  #today-chat-card .tc-tabs:has(#today-chat-terminal[hidden]) {border-color:transparent;padding:0}
  #today-chat-card .tc-tabs:has(#today-chat-terminal[hidden]) button {background:transparent;padding:0;cursor:default}
  .tc-idle {padding:16px;gap:12px;align-items:flex-start}
  .tc-idle p {margin:0}
  #today-chat-card.tc-watching > :not(#today-chat-back,#today-chat-head,#today-chat-to,.tc-pop,.tc-viewer){display:none}
  #today-chat-back{display:flex;align-items:center;gap:8px;flex:none;min-width:0;padding:6px 12px;border-bottom:1px solid var(--border);font-size:13px}
  #today-chat-back[hidden]{display:none}
  #today-chat-card #today-chat-back button{flex:none;border:1px solid var(--border);border-radius:8px;padding:4px 10px;font-size:13px;font-weight:600}
  #today-chat-back span{min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;color:var(--muted-foreground)}
  .tc-viewer {display:flex;flex-direction:column;min-height:0;flex:1;overflow:hidden;border-radius:0 0 13px 13px}
  .tc-screen {flex:1;overflow:auto;min-height:0;background:#1b1b1f;padding:6px}
  .tc-screen > .xterm {width:max-content;height:fit-content}
  .tc-controls {display:flex;align-items:center;padding:8px 12px;gap:8px;font-size:14px}
  .tc-controls [role=status] {flex:1;overflow-wrap:anywhere}
  .tc-type {padding:8px 12px 10px;border-top:1px solid var(--border)}
  .tc-type input {box-sizing:border-box;width:100%;font-size:16px;color:inherit;background:transparent;border:1px solid var(--border);border-radius:8px;padding:9px 10px}
  .tc-type div {display:flex;gap:6px;margin-top:8px;overflow-x:auto}
  #today-chat-card .tc-type button {flex:none;border:1px solid var(--border);border-radius:8px;min-width:40px;min-height:38px;padding:4px 9px;font-size:14px;touch-action:manipulation}
  .tc-partial {margin:0;padding:0 12px 8px;color:var(--muted-foreground);font-size:13px}
  #today-chat-card #today-chat-keyboard {border:1px solid var(--border);font-weight:600}
  #today-chat-card #today-chat-keyboard:disabled {cursor:default}
  .tc-dot{display:inline-block;width:9px;height:9px;border-radius:50%;flex:none;background:var(--off,#aaa)}
  .tc-dot.live{background:var(--ok,#179557)}
  .tc-label{overflow-wrap:anywhere;min-width:0;font-size:14px}
  .tc-label strong{font-size:15px;font-weight:600}
  .tc-label > span:not(.agent-badge),.tc-state,.tc-empty,.tc-agent small,.tc-who,#today-chat-state {color:var(--muted-foreground)}
  .tc-pop {position:absolute;top:var(--tc-pop,104px);left:16px;right:16px;padding:6px;z-index:3;max-height:65%;overflow:auto;background:var(--card);border:1px solid var(--border);border-radius:12px;box-shadow:0 8px 30px #0002}
  #today-chat-card .tc-agent {display:flex;gap:10px;align-items:center;text-align:left;width:100%;padding:10px}
  #today-chat-card .tc-agent[aria-current=true] {background:var(--muted)}
  .tc-agent[aria-current=true]::after {content:'✓';margin-left:auto}
  #today-chat-card .tc-agent:focus-visible {outline:2px solid var(--primary);outline-offset:-2px}
  #today-chat-card.tc-locked #today-chat-terminal,
  #today-chat-card.tc-locked > :not(#today-chat-head,#today-chat-notice) {display:none}
  #today-chat-card.tc-locked #today-chat-notice {text-align:center}
  .tc-agent small:not(.tc-state) {display:block;white-space:normal}
  .tc-state{font-size:12px;margin-left:6px;white-space:nowrap}
  .tc-agent .tc-label small.tc-goal {white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .tc-state.tc-stopped,.tc-state.tc-writing {white-space:normal}
  #today-chat-agent .tc-context {display:block;color:var(--muted-foreground);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .tc-pop .tc-count {display:block;padding:8px 10px;color:var(--muted-foreground)}
  .tc-pop input[type=search]{width:100%;box-sizing:border-box;font:inherit;color:inherit;background:var(--card);border:1px solid var(--border);border-radius:8px;padding:8px;position:sticky;top:0}
  #today-chat-alert .tc-ask-acts{display:flex;flex-wrap:wrap;gap:6px;margin-top:6px}
  #today-chat-alert .tc-ask-acts button{border:1px solid var(--border);border-radius:8px;min-height:32px;padding:4px 10px;background:var(--card,#fff);cursor:pointer}
  #today-chat-card #today-chat-sprint{border:1px solid var(--border);max-width:100%;overflow-wrap:anywhere;text-align:left}
  #today-chat-agent::after,#today-chat-sprint::after{content:'';display:inline-block;flex:none;width:7px;height:7px;margin:-4px 3px 0 auto;border:solid var(--muted-foreground);border-width:0 2px 2px 0;transform:rotate(45deg)}
  #today-chat-sprint::after{margin:0 3px 3px 9px}
  .tc-empty {font-size:14px}
  #today-chat-agent .tc-label {flex:1}
  #today-chat-slot {container-type:inline-size}
  #today-chat-card #today-chat-to .agent-badge {border:1px solid var(--border);padding:4px 10px;border-radius:10px;font-size:13px;font-weight:600;min-height:38px;align-self:center}
  .tc-label > .agent-badge {display:flex;margin-top:3px}
  @container (max-width:560px){#today-chat-to :is(.ab-word,.agent-badge:not([data-how=unknown]) .ab-how){display:none} #today-chat-to [data-how=estimate] .ab-level span:not(.ab-how)::after{content:'~'} #today-chat-to .ab-level svg{font-size:.8em} #today-chat-to .agent-badge{column-gap:.35rem}}
  @container (max-width:410px){.tc-label > span:not(.agent-badge):not(:empty){display:block}.tc-label > span:not(.agent-badge):not(:empty) + .tc-state{margin:0} .tc-label > .agent-badge{font-size:.72rem;column-gap:.4rem} #today-chat-card #today-chat-agent{flex-basis:9rem}}
  #today-chat-card #today-chat-agent:hover{background:var(--muted)}
  #today-chat-card #today-chat-send {white-space:normal;max-width:42%}
  .tc-pop #today-chat-assign {display:block;text-align:left;width:100%;padding:10px;border-top:1px solid var(--border);border-radius:0;color:var(--primary);font-weight:600}
  #today-chat-list{flex:1;min-height:4rem;overflow:auto;padding:16px;display:flex;flex-direction:column;gap:14px}
  .tc-msg{flex:none;align-self:flex-start;max-width:88%;border-radius:14px 14px 14px 4px;padding:10px 14px;white-space:pre-wrap;overflow-wrap:anywhere;background:var(--muted)}
  .tc-msg.tc-answer{white-space:normal}
  .tc-answer :is(p,ul,ol,pre,table,blockquote,h1,h2,h3,h4,h5,h6){margin:0}
  .tc-answer > * + :is(p,ul,ol,pre,table,blockquote,h1,h2,h3,h4,h5,h6),.tc-answer li > * + *{margin-top:.65em}
  .tc-answer :is(h1,h2,h3,h4,h5,h6){font:inherit;font-weight:700}
  .tc-answer :is(ul,ol){padding-left:1.5em}
  .tc-answer ul{list-style:disc}
  .tc-answer ol{list-style:decimal}
  .tc-answer li + li,.tc-answer li > :is(ul,ol){margin-top:.3em}
  .tc-answer :is(code,pre){font:.9em ui-monospace,SFMono-Regular,Menlo,monospace;background:color-mix(in srgb,currentColor 10%,transparent);border-radius:5px}
  .tc-answer code{padding:.1em .3em}
  .tc-answer pre{padding:.6em .8em;overflow-x:auto}
  .tc-answer pre code{padding:0;font-size:1em;background:none}
  .tc-answer blockquote{padding-left:.8em;border-left:3px solid var(--border)}
  .tc-answer table{display:block;overflow-x:auto;border-collapse:collapse;overflow-wrap:normal}
  .tc-answer :is(th,td){padding:.3em .6em;border:1px solid var(--border);text-align:left}
  .tc-owner{align-self:flex-end;border-radius:14px 14px 4px 14px;background:var(--primary);color:var(--on-accent,white)}
  .tc-owner a {color:inherit}
  .tc-who{font-size:12px;margin-top:3px}
  .tc-owner .tc-who{color:inherit}
  .tc-msg{position:relative}
  .tc-day{flex:none;align-self:center;font-size:12px;color:var(--muted-foreground);user-select:none;-webkit-user-select:none}
  #today-chat-card .tc-time{display:block;margin:2px -4px -4px auto;padding:3px 4px;font-size:12px;line-height:1.5;white-space:nowrap;color:var(--muted-foreground);user-select:none;-webkit-user-select:none}
  #today-chat-card .tc-time:hover{background:transparent}
  #today-chat-card .tc-owner .tc-time{color:inherit;opacity:.85}
  #today-chat-card .tc-owner .tc-time:is(:focus-visible,[data-open]){opacity:1}
  .tc-time::after{content:attr(data-full);display:none;position:absolute;bottom:4px;left:0;z-index:2;width:max-content;max-width:min(17rem,calc(100cqw - 64px));box-sizing:border-box;padding:4px 8px;white-space:normal;text-align:left;background:var(--card);color:var(--foreground);border:1px solid var(--border);border-radius:8px;box-shadow:0 4px 14px #0002}
  .tc-owner .tc-time::after{left:auto;right:0}
  .tc-time:focus-visible::after,.tc-time[data-open]::after{display:block}
  @media (hover:hover){.tc-time:hover::after{display:block}}
  #today-chat-form {display:flex;gap:8px;align-items:end;border:1px solid var(--border);margin:12px 16px 16px;padding:9px;border-radius:12px}
  #today-chat-form:focus-within{border-color:var(--primary)}
  #today-chat-mention{margin:10px 16px -4px;font-size:.85rem;color:var(--muted-foreground);overflow-wrap:anywhere}
  #today-chat-mention:has(+ #today-chat-form[hidden]){display:none}
  #today-chat-input {flex:1;resize:none;padding:4px;min-width:0;outline:none}
  #today-chat-card #today-chat-send{background:var(--primary);color:var(--on-accent,white);font-weight:600;padding:7px 15px}
  #today-chat-launch,#today-chat-notice:not(:empty){padding:8px 16px 0;font-size:14px}
  #today-chat-launch{display:flex;flex-wrap:wrap;gap:8px 16px;align-items:center}
  .tc-start{flex:1 0 100%}
  #today-chat-card #today-chat-project{border:1px solid var(--border);border-radius:6px;padding:4px;max-width:100%;background:var(--card)}
  #today-chat-alert{flex:0 1 auto;min-height:2.5rem;overflow-y:auto;margin:12px 16px 0;padding:8px 10px;border:1px solid var(--border);border-radius:10px;background:var(--muted)}
  #today-chat-alert[hidden]{display:none}
  #today-chat-alert>h2,#today-chat-alert .meta,#today-chat-alert .reason,#today-chat-alert .what{display:none}
  #today-chat-alert .bd-need{margin:0}
  #today-chat-menu {top:44px;left:auto;min-width:190px}
  #today-chat-menu a {display:block;padding:9px 14px;color:inherit;border-radius:8px;text-decoration:none}
  #today-chat-menu a:hover {background:var(--muted)}
  #today-chat-card #today-chat-sound:not([hidden]){display:inline-flex;align-items:center;justify-content:center;flex:none;box-sizing:border-box;width:36px;height:36px;padding:0;border:0;border-radius:6px;background:transparent;color:var(--foreground);line-height:1}
  #today-chat-card #today-chat-sound[aria-pressed=false]{color:var(--muted-foreground)}
  #today-chat-card #today-chat-sound:hover{background:var(--muted);color:var(--primary)}
  #today-chat-card #today-chat-sound:focus-visible{outline:2px solid var(--primary);outline-offset:1px}
  #today-chat-card #today-chat-sound svg{width:18px;height:18px;flex:none}
  @media (max-width:640px),(pointer:coarse){#today-chat-card #today-chat-sound:not([hidden]){width:44px;height:44px;min-width:44px;min-height:44px}}
  #today-chat-card #today-chat-new-message:not([hidden]){display:inline-flex;align-items:center;justify-content:center;flex:none;box-sizing:border-box;width:38px;height:38px;min-width:38px;min-height:38px;padding:0;border:1px solid var(--border);border-radius:10px;align-self:center;line-height:1}
  #today-chat-card #today-chat-new-message svg{width:18px;height:18px;flex:none}
  #today-chat-card #today-chat-new-message[aria-expanded=true]{border-color:var(--primary);background:var(--muted)}
  #today-chat-card #today-chat-new-message:focus-visible{outline:2px solid var(--primary);outline-offset:1px}
  @media (max-width:640px),(pointer:coarse){#today-chat-card #today-chat-new-message:not([hidden]){width:44px;height:44px;min-width:44px;min-height:44px}}
  #today-chat-recipients{display:flex;flex-direction:column;flex:none;gap:6px;padding:6px 16px;border-bottom:1px solid var(--border);font-size:13px;background:color-mix(in srgb,var(--muted) 45%,transparent)}
  .tc-rcpt-bar{display:flex;align-items:center;gap:6px;min-width:0}
  .tc-rcpt-bar.tc-rcpt-open{align-items:flex-start}
  .tc-rcpt-rows{flex:1;min-width:0;display:flex;flex-direction:column;gap:6px}
  #today-chat-card .tc-rcpt-toggle{flex:none;display:inline-flex;align-items:center;justify-content:center;box-sizing:border-box;min-width:26px;min-height:26px;padding:3px 6px;border-radius:6px;font-size:13px}
  #today-chat-card .tc-rcpt-toggle:focus-visible{outline:2px solid var(--primary);outline-offset:1px}
  .tc-rcpt-summary{flex:1;min-width:0;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;line-height:1.4}
  .tc-rcpt-toggle::after{content:'';flex:none;width:6px;height:6px;margin-top:-2px;border:solid var(--muted-foreground);border-width:0 1.75px 1.75px 0;transform:rotate(45deg)}
  .tc-rcpt-toggle[aria-expanded=true]::after{margin-top:3px;transform:rotate(-135deg)}
  .tc-rcpt-row{display:flex;flex-wrap:wrap;align-items:center;gap:6px;min-width:0}
  .tc-rcpt-label{font-weight:600;color:var(--muted-foreground);min-width:22px}
  .tc-chip{display:inline-flex;align-items:center;gap:4px;padding:2px 8px;border-radius:999px;border:1px solid var(--border);background:var(--card);font-size:13px;max-width:100%}
  .tc-chip.tc-chip-cc{opacity:.85;border-style:dashed}
  #today-chat-card .tc-chip button{padding:0 3px;border-radius:50%;font-size:13px;line-height:1.2}
  #today-chat-card button.tc-chip-name{display:inline-block;padding:0;margin:0;border-radius:4px;font-size:inherit;line-height:inherit;vertical-align:baseline;color:var(--primary);font-weight:500}
  #today-chat-card button.tc-chip-name:hover{background:transparent;text-decoration:underline;text-underline-offset:2px}
  #today-chat-card button.tc-chip-name:focus-visible{outline:2px solid var(--primary);outline-offset:1px}
  #today-chat-card .tc-chip button.tc-chip-name{padding:0;border-radius:4px}
  #today-chat-card .tc-rcpt-select{border:1px solid var(--border);border-radius:8px;padding:3px 6px;font-size:13px;background:var(--card);max-width:100%;min-width:0}
  #today-chat-history{display:flex;flex-wrap:wrap;flex:none;align-items:center;justify-content:space-between;gap:6px;padding:5px 16px;font-size:12px;color:var(--muted-foreground);border-bottom:1px solid color-mix(in srgb,var(--border) 50%,transparent)}
  #today-chat-history a{margin-left:auto;color:var(--primary);text-decoration:none;font-weight:500}
  #today-chat-history a:hover{text-decoration:underline}
  #today-chat-card #today-chat-history button.tc-messages-link{margin-left:auto;padding:2px 6px;border-radius:6px;color:var(--primary);font-weight:500}
  #today-chat-card #today-chat-history button.tc-messages-link:hover{text-decoration:underline}
  .tc-room-notice{flex:none;padding:10px 12px;border:1px solid var(--border);border-radius:10px;background:var(--muted);color:var(--foreground);font-size:13px;line-height:1.45}
  .tc-room-note{flex:none;align-self:center;max-width:92%;padding:6px 12px;border-radius:10px;border:1px solid var(--border);background:var(--card);color:var(--muted-foreground);font-size:13px;text-align:center;overflow-wrap:anywhere}
  .tc-speaker{font-size:12px;font-weight:600;color:var(--muted-foreground);margin-bottom:3px}
  .tc-to-line{font-size:12px;margin-top:3px;opacity:.9}
  .tc-room-heading{display:block;padding:8px 10px 4px;border-top:1px solid var(--border);margin-top:4px;color:var(--muted-foreground);font-size:12px;font-weight:600}
  #today-chat-card .tc-room-row{display:flex;gap:10px;align-items:center;text-align:left;width:100%;padding:10px}
  #today-chat-card .tc-room-row[aria-current=true]{background:var(--muted)}
  #today-chat-card .tc-new .tc-label,#today-chat-card .tc-new .tc-room-title{font-weight:700}
  .tc-room-row[aria-current=true]::after{content:'✓';margin-left:auto}
  .tc-room-title{font-size:14px;font-weight:600}
  #today-chat-team-hint{padding:4px 16px 0;color:var(--muted-foreground);font-size:13px}
  `));
  const account = slot.dataset.hosted;
  // The hub sets data-terminal="off" when the browser terminal is off.
  // The Terminal tab then only shows the sentence in the viewer's
  // place; no terminal request is ever sent.
  const terminalOff = slot.dataset.terminal === 'off';
  const agent = button('agent', '');
  const terminal = button('terminal', 'Terminal');
  terminal.hidden = true;
  const chat = button('chat', 'Chat');
  chat.className = 'tc-title';
  const tabs = el('div', {class:'tc-tabs', role:'group', 'aria-label':'View'}, chat, terminal);
  const phoneHint = el('small', {}, 'Allow Terminal for this phone in Phone access on your computer.');
  phoneHint.hidden = true;
  const teamHint = el('small', {id: 'today-chat-team-hint', role: 'status'},
    'Allow Team in Phone access on your computer to choose people for a new group.');
  teamHint.hidden = true;
  const viewer = el('section', {class:'tc-viewer', 'aria-label':'Agent terminal'},
    el('div', {class:'tc-controls'}, el('span', {role:'status'}), button('keyboard', 'Take the keyboard')),
    el('p', {class:'tc-partial'}, 'Showing recent output. Parts of the picture may be missing.'),
    el('div', {class:'tc-screen'}));
  viewer.hidden = true;
  // The Terminal side of an agent that has no screen to show.
  const idleText = el('p', {role:'status'});
  const startSession = button('start-session', 'Start a session');
  startSession.className = 'tc-switch';
  const idle = el('section', {class:'tc-viewer tc-idle', 'aria-label':'No terminal'}, idleText, startSession);
  idle.hidden = true;
  // The sentence shown when the hub reports the browser terminal is off.
  // It takes the viewer's place; choosing the tab sends no request.
  const off = el('section', {class:'tc-viewer tc-idle', 'aria-label':'Terminal'},
    el('p', {role:'status'}, 'The terminal is not supported on dhnt.io. Open it on your computer or on your home network.'));
  off.hidden = true;
  const people = el('div', {
    class: 'tc-pop',
    id: 'today-chat-people'
  });
  const newMsgBtn = el('button', {
    type: 'button',
    id: 'today-chat-new-message',
    'aria-label': 'New message',
    title: 'Write to several agents',
    'aria-expanded': 'false'
  }, svgIcon('M12 5v14M5 12h14'));
  newMsgBtn.hidden = true;
  const to = el('div', {
    id: 'today-chat-to'
  }, agent, newMsgBtn);
  const recipients = el('div', {
    id: 'today-chat-recipients',
    'aria-label': 'Recipients'
  });
  recipients.hidden = true;
  const historyBar = el('div', {
    id: 'today-chat-history'
  });
  historyBar.hidden = true;
  const list = el('div', {
    id: 'today-chat-list',
    'aria-live': 'polite'
  });
  let listAtBottom = true;
  list.addEventListener('scroll', () => {
    listAtBottom = list.scrollHeight - list.clientHeight - list.scrollTop < 40;
  }, {passive: true});
  function scrollListToBottom() {
    list.scrollTop = list.scrollHeight;
    listAtBottom = true;
  }
  if (typeof ResizeObserver === 'function') {
    new ResizeObserver(() => {
      if (listAtBottom) list.scrollTop = list.scrollHeight;
    }).observe(list);
  }
  const availability = el('div', {
    class: 'tc-empty',
    role: 'status'
  });
  availability.style.padding = '8px 16px';
  availability.hidden = true;
  const notice = el('div', {
    id: 'today-chat-notice',
    role: 'status'
  });
  const launch = el('div', {
    id: 'today-chat-launch'
  });
  const input = el('textarea', {
    id: 'today-chat-input',
    rows: 3,
    'aria-label': 'Message'
  });
  const send = button('send', 'Send');
  send.type = 'submit';
  const form = el('form', {
    id: 'today-chat-form'
  }, input, send);
  // One quiet line above the composer when an @name reaches no one (A-274).
  const mentionNote = el('p', {id: 'today-chat-mention', role: 'status'});
  mentionNote.hidden = true;
  const replying = button('cancel-reply', '');
  replying.hidden = true;
  replying.onclick = () => {
    replying.hidden = true;
    delete replying.dataset.update;
  };
  form.prepend(replying);
  const alertHost = el('div', { id: 'today-chat-alert', role: 'alert' });
  alertHost.hidden = true;
  alertHost.dataset.sounds = '0';
  const soundBtn = button('sound', '');
  soundBtn.setAttribute('aria-label', 'Sound');
  soundBtn.title = 'Arrival sound for a new question';
  // The way back to the meeting a participant name was tapped in (A-262).
  const backButton = button('back-button', 'Back to the meeting');
  const backTitle = el('span', {id: 'today-chat-back-title'});
  const backBar = el('div', {id: 'today-chat-back', role: 'navigation', 'aria-label': 'Way back'}, backButton, backTitle);
  backBar.hidden = true;
  const head = el('div', {
    id: 'today-chat-head'
  }, tabs, soundBtn);
  const card = el('div', {
    id: 'today-chat-card'
  }, backBar, head, to, recipients, people, historyBar, list, phoneHint, teamHint, availability, notice, launch, alertHost, mentionNote, form, viewer, idle, off);
  slot.replaceChildren(card);
  // A question that newly starts waiting on the person shows above the
  // input (A-183/A-184). The light Needs read says what is newest; the
  // full board is fetched once per new question and drawn by the same
  // Needs you part, so answering keeps its endpoint and rules. Old
  // questions at load and reports never sound: the light read counts
  // only questions waiting on the person.
  let alertTouched = false, alertPrimed = false, alertShownID = '', alertSounds = 0, alertAudio = null;
  let alertLastCount = -1, alertLastNewest = null, alertReading = false, alertStopped = false, alertTimer = null;
  const alertSeen = new Set();
  let alertOpen = [];
  let alertSoundOn = true;
  try { alertSoundOn = localStorage.getItem('today.chat.sound') !== 'off'; } catch {}
  const BELL_ON_PATH = 'M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9M13.7 21a2 2 0 0 1-3.4 0';
  const BELL_OFF_BODY = 'M8.67 3A6 6 0 0 1 18 8c0 1.9.33 3.56.63 5M6.26 6.26A5.86 5.86 0 0 0 6 8c0 7-3 9-3 9h14M13.7 21a2 2 0 0 1-3.4 0';
  const BELL_OFF_SLASH = 'M3 3l18 18';
  function drawAlertSound() {
    soundBtn.replaceChildren(alertSoundOn ? svgIcon(BELL_ON_PATH) : svgIcon(BELL_OFF_BODY, BELL_OFF_SLASH));
    soundBtn.setAttribute('aria-pressed', String(alertSoundOn));
  }
  drawAlertSound();
  soundBtn.onclick = () => {
    alertSoundOn = !alertSoundOn;
    try { localStorage.setItem('today.chat.sound', alertSoundOn ? 'on' : 'off'); } catch {}
    drawAlertSound();
  };
  for (const ev of ['pointerdown', 'keydown']) window.addEventListener(ev, () => { alertTouched = true; }, { capture: true, passive: true });
  function playAlertSound() {
    if (!alertSoundOn || !alertTouched) return;
    try {
      const AC = window.AudioContext || window.webkitAudioContext;
      if (!AC) return;
      alertAudio = alertAudio || new AC();
      if (alertAudio.state === 'suspended') alertAudio.resume();
      const t0 = alertAudio.currentTime;
      const osc = alertAudio.createOscillator(), gain = alertAudio.createGain();
      osc.type = 'sine';
      osc.frequency.setValueAtTime(880, t0);
      osc.frequency.setValueAtTime(660, t0 + 0.12);
      gain.gain.setValueAtTime(0.0001, t0);
      gain.gain.exponentialRampToValueAtTime(0.18, t0 + 0.02);
      gain.gain.exponentialRampToValueAtTime(0.0001, t0 + 0.22);
      osc.connect(gain);
      gain.connect(alertAudio.destination);
      osc.start(t0);
      osc.stop(t0 + 0.24);
      alertSounds += 1;
      alertHost.dataset.sounds = String(alertSounds);
    } catch {}
  }
  function stopAlertPolling() {
    alertStopped = true;
    if (alertTimer) { clearInterval(alertTimer); alertTimer = null; }
  }
  function alertVibrate() {
    if (!alertSoundOn || !alertTouched) return;
    try { if (navigator.vibrate) navigator.vibrate(180); } catch {}
  }
  // The light read only says how many wait and which is newest, so the
  // full board is read when that pair changes. Every waiting question is
  // remembered by ID from the first board read; an ID is marked seen
  // only after its board read has succeeded and it was shown or sounded.
  // Each read names the questions drawn here, so the computer shows no
  // notice for them (A-229).
  function needsRead() {
    return '/api/sprint/needs' + (alertOpen.length ? '?shown=' + alertOpen.map(encodeURIComponent).join(',') : '');
  }
  async function pollChatAlert() {
    if (alertStopped || alertReading || document.hidden || slot.hidden) return;
    alertReading = true;
    let drawn = false;
    try {
      const res = await fetch(needsRead(), { cache: 'no-store', credentials: 'same-origin' });
      if (res.status === 401 || res.status === 403) { stopAlertPolling(); return; }
      if (!res.ok) return;
      const light = await res.json();
      if (document.hidden) return;
      const count = light && Number.isFinite(light.count) ? light.count : 0;
      const newestID = light && light.newest_approval && light.newest_approval.id ? String(light.newest_approval.id) : '';
      if (alertPrimed && count === alertLastCount && newestID === alertLastNewest) return;
      const full = await fetch('/api/sprint', { cache: 'no-store', credentials: 'same-origin' });
      if (full.status === 401 || full.status === 403) { stopAlertPolling(); return; }
      if (!full.ok) return;
      const board = await full.json();
      if (document.hidden) return;
      const asks = (board.needs_you || []).filter(n => n && !n.report);
      const mine = asks.find(n => String(n.id || n.short) === newestID);
      // The board can lag the light read. Leave the previous pair intact
      // so the next tick retries even if the light response stays the same.
      if (newestID ? !mine : asks.length) return;
      alertLastCount = count;
      alertLastNewest = newestID;
      alertOpen = asks.map(n => String(n.id || n.short));
      for (const n of asks) {
        const id = String(n.id || n.short);
        if (alertSeen.has(id)) continue;
        if (alertPrimed) { alertVibrate(); playAlertSound(); }
        alertSeen.add(id);
        drawn = true;
      }
      alertPrimed = true; // what was open at load shows too, only without a sound
      if (!mine) {
        if (alertShownID) { alertHost.hidden = true; alertHost.replaceChildren(); alertShownID = ''; }
        return;
      }
      if (window.bashyBoard && typeof window.bashyBoard.renderNeeds === 'function') {
        window.bashyBoard.renderNeeds({ needs_you: [mine], can_answer: board.can_answer, phone: board.phone }, alertHost, pollChatAlert, { plain: true });
        alertHost.hidden = false;
      } else {
        alertHost.replaceChildren();
        const open = el('button', { type: 'button' }, 'Open question');
        open.onclick = () => {
          const top = document.getElementById('today-needs');
          if (top) { top.hidden = false; top.scrollIntoView({ block: 'nearest' }); }
          else location.assign('sprint/#needs');
        };
        alertHost.append(el('span', {}, String(mine.title || mine.description || 'A question needs you')), document.createTextNode(' '), open);
        alertHost.hidden = false;
      }
      alertShownID = String(mine.id || mine.short);
    } catch {}
    finally {
      alertReading = false;
      if (drawn && !document.hidden) fetch(needsRead(), { cache: 'no-store', credentials: 'same-origin' }).catch(() => {});
    }
  }
  // Away from the computer the hub carries the question and the answer. The
  // answer names the digest of the text shown here, so a question that
  // changed in the meantime is not answered.
  let awayShown = '', awayBusy = false, awaySaid = '', awayGen = 0, awayReading = -1, awayWait = 0;
  function awayRequest(body) {
    return fetch('/api/today/needs', {
      method: 'POST', cache: 'no-store', credentials: 'same-origin', redirect: 'error',
      headers: {'Content-Type': 'application/json', 'X-Today-Account': account, 'X-Today-Machine': machine},
      body: JSON.stringify(body)
    });
  }
  function clearAway() {
    awayShown = '';
    alertHost.hidden = true;
    alertHost.replaceChildren();
  }
  const waitingText = more => more ? more + ' more waiting' : '';
  function drawAway(n, more, said) {
    const note = el('p', {role: 'status'}, said);
    const count = el('small', {class: 'tc-ask-more'}, waitingText(more));
    const acts = el('div', {class: 'tc-ask-acts'});
    const answer = async (verdict, option) => {
      awayBusy = true;
      for (const b of acts.children) b.disabled = true;
      note.textContent = 'Sending\u2026';
      let res, body = {};
      try {
        res = await awayRequest({op: 'answer', request_id: n.id, verdict, option_id: option, digest: n.digest});
        body = await res.json();
      } catch {}
      awayBusy = false;
      if (res?.status === 200) {
        note.textContent = awaySaid = 'Your answer is recorded.';
        awayShown = '';
        askNow();
        return;
      }
      note.textContent = body.error || 'The answer is not confirmed. Look again in a moment.';
      if (body.signin) note.append(' ', el('a', {href: body.signin}, 'Sign in again'));
      // Sent but not confirmed: never offer to send it a second time.
      if (res && res.status !== 202 && res.status !== 409) for (const b of acts.children) b.disabled = false;
      // Kept across the redraw that the fresh list may bring.
      awaySaid = note.textContent;
      askNow();
    };
    const choice = (label, verdict, option) => {
      const b = el('button', {type: 'button'}, label);
      b.onclick = () => answer(verdict, option);
      acts.append(b);
    };
    const options = n.options || [];
    for (const o of options) choice(o.label || o.id, 'allow', o.id);
    if (!options.length) choice('Allow', 'allow', '');
    choice(options.length ? 'Decline all' : 'Deny', 'deny', '');
    const about = [n.asker && 'from ' + n.asker, n.deadline_local && 'due ' + n.deadline_local,
      n.risks?.length && 'risk ' + n.risks.join(', ')].filter(Boolean).join(' \u00b7 ');
    alertHost.replaceChildren(el('strong', {}, n.title), el('p', {}, n.description || ''), el('small', {}, about), count, acts, note);
    alertHost.hidden = false;
  }
  // A later askNow outdates a list that is still on its way.
  async function pollAway() {
    if (awayReading === awayGen || awayBusy || !machine || document.hidden || slot.hidden) return;
    if (awayWait > 0) { awayWait--; return; }
    const gen = awayReading = awayGen, asked = machine;
    const outdated = () => awayBusy || gen !== awayGen || asked !== machine;
    try {
      const res = await awayRequest({op: 'list'});
      if (outdated()) return;
      // A computer that is off or old answers nothing here: ask less often.
      if (!res.ok) {
        awayWait = 1;
        // Just after an answer, leave its outcome to be read.
        if (!awaySaid && res.status !== 429) clearAway();
        awaySaid = '';
        return;
      }
      const body = await res.json();
      if (outdated()) return;
      const n = body.needs?.[0], said = awaySaid;
      awaySaid = '';
      if (!n) {
        clearAway();
        if (said) { alertHost.replaceChildren(el('p', {role: 'status'}, said)); alertHost.hidden = false; }
        return;
      }
      const key = asked + ' ' + n.id + ' ' + n.digest;
      if (key === awayShown) {
        alertHost.querySelector('.tc-ask-more').textContent = waitingText(body.more);
        return;
      }
      awayShown = key;
      drawAway(n, body.more, said);
    } catch { if (gen === awayGen) awayWait = 1; }
    finally { if (awayReading === gen) awayReading = -1; }
  }
  function askNow() {
    if (!account) return;
    awayGen++;
    awayWait = 0;
    pollAway();
  }
  // The local Needs endpoints belong to the console only.
  if (account) {
    soundBtn.hidden = true;
    setInterval(pollAway, 15000);
    document.addEventListener('visibilitychange', () => { if (!document.hidden) askNow(); });
  } else {
    pollChatAlert();
    alertTimer = setInterval(pollChatAlert, 3000);
    document.addEventListener('visibilitychange', () => { if (!document.hidden) pollChatAlert(); });
  }
  // A wait's Open terminal button (dashboard.js) asks for that agent's
  // terminal here, in place, instead of leaving the chat. A participant
  // name in an open room goes the same way: the direct chat with that
  // agent opens with Terminal selected, leaving the room even when that
  // agent is already the chosen one.
  function openWaitingTerminal(target) {
    const a = typeof target === 'string'
      ? agents.find(x => x.session_key && x.session_key === target) : target;
    if (!a) { status('This terminal is no longer available.'); return; }
    if (a.id !== active || roomMode === 'room') choose(a, false);
    if (current() === a && !terminal.hidden && !terminal.disabled) terminal.click();
  }
  document.addEventListener('today-wait-open', e => openWaitingTerminal(e.detail.session));
  // "Discuss with" on a request card (dashboard.js). The reference waits in the
  // message field for the person's words; it is never sent from here.
  function openDiscuss() {
    let ask;
    try { ask = JSON.parse(sessionStorage.getItem('today.discuss')); } catch {}
    if (!ask || !agents.length) return;
    try { sessionStorage.removeItem('today.discuss'); } catch {}
    const named = a => [a.name, a.memberName, a.nick].includes(ask.from);
    const takes = a => a.running && !a.stopped && !a.one_shot;
    // A read after this one redraws the list with new objects; the offer
    // below may be pressed later, so find its agent in the list of now.
    const write = was => {
      const a = agents.find(o => o.id === was.id) || was;
      choose(a);
      if (current() !== a) return;
      if (!input.value.includes(ask.draft.trim())) input.value = ask.draft + input.value;
      drafts.write(input.value);
      input.focus({preventScroll: true});
      input.scrollIntoView({block: 'nearest'});
      input.setSelectionRange(input.value.length, input.value.length);
    };
    const asker = agents.find(a => named(a) && takes(a));
    if (asker) return write(asker);
    const boss = bossOf(agents.find(named) || {});
    const offer = boss && el('button', {type: 'button', id: 'today-chat-boss'}, 'Discuss with ' + boss.nick);
    if (offer) offer.onclick = () => { notice.replaceChildren(); write(boss); };
    status(ask.label + ' is not running now.', offer);
  }
  const seatName = /^(?:(manager|supervisor):[1-9][0-9]*|(?:window|member):[a-f0-9]{32})$/;
  // Use the same controls around the local feed, the hosted frame and the
  // hosted text view. Neither pane is remounted when the layout changes.
  function installLayout() {
    const layout = slot.closest('#today-layout,.today-panes');
    if (!layout && slot.parentElement.id === 'app') {
      const show = document.getElementById('chat-btn');
      const close = button('hide', '×');
      close.title = 'Close chat';
      close.setAttribute('aria-label', close.title);
      head.append(close);
      function open() {
        slot.hidden = false;
        show.hidden = true;
        show.setAttribute('aria-expanded', 'true');
        slot.scrollIntoView({block: 'end'});
        close.focus({preventScroll: true});
      }
      show.onclick = () => { open(); load(); pollChatAlert(); };
      close.onclick = () => {
        terminalView?.hide();
        slot.hidden = true;
        show.hidden = false;
        show.setAttribute('aria-expanded', 'false');
        show.focus();
      };
      open();
      return () => {};
    }
    if (!layout) return () => {};
    const page = layout.firstElementChild;
    if (!page || page === slot) return () => {};
    const hosted = !!slot.dataset.hosted;
    const prefs = 'today.layout.' + (slot.dataset.hosted || 'local');
    const initial = hosted ? 68 : 57;
    let percent = initial,
      closed = '',
      asked = false;
    try {
      // Each tab keeps its own; a new tab starts with the last one anywhere.
      const value = JSON.parse(sessionStorage.getItem(prefs) || localStorage.getItem(prefs));
      if (Number.isFinite(value?.percent)) percent = value.percent;
      if (['chat', 'page'].includes(value?.closed)) closed = value.closed;
      // The chat icon on another page asks for the chat (page_links.js).
      if (!hosted && sessionStorage.getItem('today.chat') === 'open') {
        sessionStorage.removeItem('today.chat');
        closed = ''; // the page asked from is beside it
        asked = true;
      }
    } catch {}

    function save() {
      const value = JSON.stringify({
        percent,
        closed
      });
      for (const store of ['sessionStorage', 'localStorage']) try { window[store].setItem(prefs, value); } catch {}
    }
    try { sessionStorage.setItem(prefs, JSON.stringify({percent, closed})); } catch {}
    page.id ||= 'today-feed-pane';
    layout.classList.add('tc-layout');
    if (hosted) layout.classList.add('tc-hosted');
    document.head.append(el('style', {}, `
      .tc-layout.tc-layout {--tc-height:clamp(440px,calc(100dvh - 14rem),1100px);display:grid;position:relative;gap:0!important;grid-template-columns:minmax(0,1fr);grid-template-rows:46px calc(var(--tc-height) - 46px);align-items:stretch;min-width:0}
      .tc-layout.tc-hosted {--tc-card:var(--paper);--tc-height:clamp(440px,calc(100dvh - 11.5rem),1600px);box-sizing:border-box;padding:0 16px 16px;flex:none}
      .tc-layout > #today-feed-pane {grid-column:1;grid-row:2;min-width:0;box-sizing:border-box;width:100%;max-width:none;height:100%;min-height:0;margin:0;order:0;overflow:auto;background:var(--tc-card,var(--card));border:1px solid var(--border,var(--line));border-top:0;border-radius:0 0 14px 14px}
      .tc-layout > #today-chat-slot {grid-column:3;grid-row:1/3;min-width:0;order:0}
      .tc-layout .tc-edge {display:flex;align-items:center;grid-area:1/1;box-sizing:border-box;height:46px;gap:8px;padding:0 8px 0 16px;background:var(--tc-card,var(--card));border:1px solid var(--border,var(--line));border-radius:14px 14px 0 0}
      .tc-layout .tc-edge .tc-title {margin:0 auto 0 0;color:var(--foreground,var(--ink))}
      .tc-layout .tc-bar-button.tc-bar-button.tc-bar-button,#today-chat-card .tc-bar-button.tc-bar-button {font:inherit;font-size:14px;line-height:1;color:var(--muted-foreground,inherit);cursor:pointer;background:transparent;border:0;border-radius:8px;min-width:32px;min-height:32px;padding:0 9px}
      .tc-layout .tc-bar-button.tc-reopen.tc-reopen.tc-reopen,#today-chat-card .tc-bar-button.tc-reopen.tc-reopen {border:1px solid var(--border,var(--line));color:inherit}
      .tc-layout .tc-bar-button:hover {background:var(--background,var(--paper));color:inherit}
      .tc-layout .tc-bar-button:focus-visible,.tc-divider:focus-visible {outline:2px solid var(--primary,var(--accent));outline-offset:1px}
      .tc-layout .tc-reopen[data-unread]::before{content:'● ';color:var(--primary,var(--accent))}
      .tc-divider {cursor:col-resize;touch-action:none;user-select:none;grid-column:2;grid-row:1/3;align-self:stretch;position:relative;z-index:1}
      .tc-divider:before{content:'';display:block;width:1px;background:transparent;height:100%;margin:auto}
      .tc-divider:hover:before,.tc-layout.dragging .tc-divider:before{background:var(--border,var(--line))}
      .tc-divider:after{content:'';width:5px;height:36px;border-radius:6px;position:absolute;top:min(35vh,45%);left:calc(50% - 2.5px);background:var(--muted-foreground,var(--ink))}
      .tc-divider:hover:after,.tc-divider:focus:after,.tc-layout.dragging .tc-divider:after {background:var(--primary,var(--accent))}
      .tc-layout.dragging iframe {pointer-events:none}
      .tc-layout.dragging {cursor:col-resize;user-select:none}
      .tc-layout.tc-stack > #today-chat-slot {grid-area:3/1;margin-top:16px}
      .tc-layout[data-only=chat] > #today-chat-slot {grid-area:1/1/3/2;margin-top:0}
      .tc-layout[data-only=chat] > #today-feed-pane,.tc-layout[data-only=chat] > .tc-edge,.tc-layout[data-only=page] > #today-chat-slot,
      .tc-layout > [hidden],.tc-layout .tc-bar-button[hidden] {display:none!important}
      .tc-layout.tc-stack {grid-template-rows:46px auto auto}
      .tc-layout.tc-stack[data-only=chat] {grid-template-rows:auto}
      .tc-layout.tc-stack[data-only=chat] > #today-chat-slot {grid-area:1/1}
      .tc-layout.tc-stack > #today-feed-pane {height:auto}
      .tc-layout.tc-stack > #today-feed-pane > #today-feed-frame {min-height:420px}
      .tc-layout.tc-stack > iframe#today-feed-pane {height:60vh}
      .tc-layout > .tc-app {overflow:hidden}
      .tc-app > :not(#today-app-frame) {display:none!important}
      #today-app-frame {display:block;width:100%;height:100%;border:0}
      .tc-layout.tc-stack #today-app-frame {height:70vh}
    `));
    const closePage = button('hide-page', '×'),
      closeChat = button('hide', '×');
    for (const [b, label] of [
        [closePage, 'Close page'],
        [closeChat, 'Close chat']
      ]) {
      b.title = label;
      b.setAttribute('aria-label', label);
      b.className = 'tc-bar-button';
    }
    const reopen = button('reopen', '');
    reopen.className = 'tc-bar-button tc-reopen';
    // A closed chat comes back by its icon in the top bar, as on every page.
    // The hosted page has no such bar and keeps the button.
    const chatIcon = hosted ? null : document.getElementById('chat-btn');
    const wayBack = () => closed === 'chat' && chatIcon || reopen;
    chatIcon?.addEventListener('click', () => toggle(''));
    // The page's top bar is a sibling, so a hosted frame never reloads.
    const edge = el('div', {
      class: 'tc-edge'
    }, el('h2', {class:'tc-title'}, 'Brief'), closePage);
    let app = '';
    const bar = el('div', {
      role: 'separator',
      'aria-orientation': 'vertical',
      'aria-label': 'Page width',
      'aria-controls': page.id,
      tabindex: 0,
      class: 'tc-divider'
    });
    layout.append(edge, bar);
    head.append(closeChat);
    let width = 0,
      min = 0,
      max = 0;

    function size() {
      width = layout.clientWidth - 22;
      const stack = window.innerWidth <= 900 || width < 650;
      layout.classList.toggle('tc-stack', stack);
      bar.hidden = stack || !!closed;
      if (bar.hidden) {
        layout.style.gridTemplateColumns = 'minmax(0,1fr)';
        return;
      }
      min = Math.ceil(32000 / width);
      max = 100 - min;
      const value = Math.min(max, Math.max(min, percent));
      layout.style.gridTemplateColumns = (width * value / 100) + 'px 22px minmax(0,1fr)';
      bar.setAttribute('aria-valuemin', min);
      bar.setAttribute('aria-valuemax', max);
      bar.setAttribute('aria-valuenow', Math.round(value));
      bar.setAttribute('aria-valuetext', Math.round(value) + '% page');
    }

    function display() {
      if (closed) layout.dataset.only = closed === 'chat' ? 'page' : 'chat';
      else delete layout.dataset.only;
      document.dispatchEvent(new Event('bashy-panes'));
      closeChat.hidden = closePage.hidden = !!closed;
      reopen.hidden = !closed || wayBack() !== reopen;
      if (chatIcon) {
        chatIcon.hidden = closed !== 'chat';
        delete chatIcon.dataset.unread;
        chatIcon.setAttribute('aria-label', 'Show chat');
      }
      // The way back is in the top bar of the pane that is still open.
      (closed === 'page' ? head : edge).append(reopen);
      reopen.textContent = closed === 'page' ? 'Show ' + (app || 'brief') : 'Show chat';
      delete reopen.dataset.unread;
      reopen.removeAttribute('aria-label');
      size();
    }

    // On a narrow screen one stands above the other, below Needs you and the
    // stats, which fill in later. What was just opened stays in view until they
    // have, or until the person moves the page.
    let still = () => {};
    function reveal(part) {
      still();
      if (hosted || !layout.classList.contains('tc-stack')) return;
      const watch = new ResizeObserver(() => {
        part.style.scrollMarginTop = document.getElementById('bar').offsetHeight + 8 + 'px';
        part.scrollIntoView();
      });
      still = () => watch.disconnect();
      watch.observe(document.getElementById('today-page'));
      setTimeout(still, 4000);
    }
    for (const e of ['pointerdown', 'wheel', 'keydown']) window.addEventListener(e, () => still(), {passive: true, capture: true});

    function toggle(which) {
      const prior = closed;
      closed = which;
      display();
      save();
      (closed ? wayBack() : prior === 'chat' ? closeChat : closePage).focus({preventScroll: true});
      reveal(closed === 'chat' || prior === 'page' ? edge : slot);
    }
    closePage.onclick = () => toggle('page');
    closeChat.onclick = () => {
      terminalView?.hide();
      toggle('chat');
    };
    reopen.onclick = () => toggle('');

    function adjust(v) {
      percent = Math.max(min, Math.min(max, v));
      size();
      save()
    }
    bar.onkeydown = e => {
      const now = Number(bar.getAttribute('aria-valuenow'));
      const next = {
        ArrowLeft: now - 2,
        ArrowRight: now + 2,
        Home: min,
        End: max
      } [e.key];
      if (next !== undefined) {
        e.preventDefault();
        adjust(next)
      }
    };
    bar.ondblclick = () => adjust(initial);
    bar.onpointerdown = e => {
      if (!e.isPrimary || e.button !== 0) return;
      e.preventDefault();
      bar.setPointerCapture(e.pointerId);
      layout.classList.add('dragging');
    };
    bar.onpointermove = e => {
      if (!bar.hasPointerCapture(e.pointerId)) return;
      adjust(100 * (e.clientX - layout.getBoundingClientRect().left - 11) / width);
    };
    bar.onlostpointercapture = () => layout.classList.remove('dragging');
    new ResizeObserver(size).observe(layout);
    window.addEventListener('resize', size);
    display();

    // An app from the header opens in the page's side, so the chat goes on.
    // It is the app's own page without its own header, never a second version.
    const nav = hosted ? null : document.getElementById('today-nav');
    const home = new URL('today/', document.baseURI).pathname;
    const plain = e => !e.defaultPrevented && !e.button && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey;
    // The other apps open as their own page, as the server's frame rule has it.
    const mayHold = link => link.pathname === home || 'beside' in link.dataset;
    function beside(link) {
      page.querySelector('#today-app-frame')?.remove();
      app = link.pathname === home ? '' : link.textContent;
      page.classList.toggle('tc-app', !!app);
      edge.firstChild.textContent = link.textContent;
      for (const a of nav.querySelectorAll('a')) {
        if (a.pathname === link.pathname) a.setAttribute('aria-current', 'page');
        else a.removeAttribute('aria-current');
      }
      try {
        if (app) sessionStorage.setItem('today.beside', link.pathname);
        else sessionStorage.removeItem('today.beside');
      } catch {}
      if (!app) return;
      const frame = el('iframe', {id: 'today-app-frame', title: app});
      frame.style.visibility = 'hidden';
      frame.onload = () => {
        const inside = frame.contentDocument;
        inside?.head.append(Object.assign(inside.createElement('style'), {textContent: '#bar,#app-foot{display:none!important}'}));
        // A link to a chat belongs to the chat beside it.
        inside?.addEventListener('click', e => {
          const a = e.target.closest?.('a[href]');
          if (!a || !plain(e) || a.origin !== location.origin) return;
          // The sign-in page opens in no frame. Today brings this page back.
          if (a.pathname === new URL('login', document.baseURI).pathname) {
            e.preventDefault();
            return location.assign('login?next=%2Ftoday%2F');
          }
          // A request card's own link opens the chat around it (dashboard.js).
          if (a.pathname !== home || a.matches('.discuss, .ask-back')) return;
          e.preventDefault();
          const seat = new URL(a.href).searchParams.get('seat') || '';
          if (!seatName.test(seat)) return beside([...nav.children].find(l => l.pathname === home));
          if (closed) toggle('');
          wanted = seat;
          // As a choice from the list: each agent keeps its own unsent words.
          // Before the list of agents is here, its first arrival opens it.
          if (active) openWanted(true);
        }, true);
        frame.style.visibility = '';
      };
      frame.src = link.href;
      page.append(frame);
    }
    // Where the page may not hold another one, the link works as before.
    document.addEventListener('securitypolicyviolation', e => {
      const frame = page.querySelector('#today-app-frame');
      if (!frame || e.effectiveDirective !== 'frame-src' || e.blockedURI !== frame.src) return;
      try { sessionStorage.removeItem('today.beside') } catch {}
      location.assign(frame.src);
    });
    nav?.addEventListener('click', e => {
      const link = e.target.closest('a');
      if (!link || !plain(e) || !mayHold(link)) return;
      e.preventDefault();
      beside(link);
      if (closed === 'page') toggle('');
      else display();
      reveal(edge);
    });
    try {
      const last = sessionStorage.getItem('today.beside');
      const link = last && [...(nav?.querySelectorAll('a') || [])].find(a => a.pathname === last);
      if (link && mayHold(link)) {
        beside(link);
        display();
      }
    } catch {}
    if (asked) reveal(slot);
    document.addEventListener('today-discuss', () => {
      if (closed) toggle('');
      else reveal(slot);
      openDiscuss();
    });
    let lastReply;
    return messages => {
      const latest = (messages || []).findLast(m => m.role !== 'owner');
      const stamp = JSON.stringify(latest || null);
      if (latest && lastReply !== undefined && lastReply !== stamp && closed === 'chat') {
        wayBack().dataset.unread = 'true';
        wayBack().setAttribute('aria-label', 'Show chat, new reply');
      }
      lastReply = stamp;
    };
  }
  const noteReplies = installLayout();

  launch.hidden = true;

  let sprintPicker = null, refreshPeople = false;
  let boards, menu, more;
  function closeMenus() {
    if (menu) {
      menu.hidden = true;
      more.setAttribute('aria-expanded', 'false');
    }
    if (sprintPicker) {
      sprintPicker.setAttribute('aria-expanded', 'false');
      sprintPicker = null;
      refreshPeople = true;
    }
    people.hidden = true;
    if (refreshPeople) {
      refreshPeople = false;
      renderAgents();
    }
    agent.setAttribute('aria-expanded', 'false');
  }
  closeMenus();
  // The list opens right below the row that names the agent.
  function openPeople() {
    card.style.setProperty('--tc-pop', (to.offsetTop + to.offsetHeight + 6) + 'px');
    people.hidden = false;
    // In a short window the end of the list can be below the edge.
    people.scrollIntoView({block: 'nearest'});
  }
  agent.setAttribute('aria-controls', people.id);
  agent.onclick = () => {
    const open = people.hidden || sprintPicker;
    closeMenus();
    if (!open) return;
    openPeople();
    agent.setAttribute('aria-expanded', 'true');
    focusRow(people.querySelector('[aria-current=true]') || people.firstElementChild);
  };

  function focusRow(row) {
    if (!row) return;
    row.focus({
      preventScroll: true
    });
    row.scrollIntoView({
      block: 'nearest'
    });
  }
  people.onkeydown = e => {
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    const rows = Array.from(people.querySelectorAll('button'));
    if (sprintPicker && e.target.matches('input')) {
      if (e.key === 'Enter' && !e.isComposing) rows[0]?.click();
      if (!['ArrowUp', 'ArrowDown'].includes(e.key)) return;
    }
    const i = rows.indexOf(document.activeElement);
    let row;
    if (e.key === 'ArrowDown') row = rows[(i + 1) % rows.length];
    else if (e.key === 'ArrowUp') row = rows.at(i <= 0 ? -1 : i - 1);
    else if (e.key === 'Home') row = rows[0];
    else if (e.key === 'End') row = rows.at(-1);
    else if (!sprintPicker && e.key.length === 1 && e.key.trim()) {
      row = rows.slice(i + 1).concat(rows.slice(0, i + 1)).find(r => (r.querySelector('strong, .tc-room-title')?.textContent || '')
        .toLocaleLowerCase().startsWith(e.key.toLocaleLowerCase()));
    }
    if (row) {
      e.preventDefault();
      focusRow(row)
    }
  };
  document.addEventListener('click', e => {
    if (e.target !== more && !menu?.contains(e.target) && !to.contains(e.target) && !people.contains(e.target) && e.target !== sprintPicker) closeMenus()
  });
  card.addEventListener('keydown', e => {
    if (e.key === 'Escape') {
      if (menu && !menu.hidden) more.focus();
      if (!people.hidden) (sprintPicker || agent).focus();
      closeMenus()
    }
  });
  // Chat text is drawn as plain text; http, https and bashy:// addresses become
  // links through the one shared function (chat_link.js, window.bashyLinkText),
  // the same for Chat, groups and Messages on every device. Where that script
  // is not loaded, the text stays plain. No HTML is parsed, nothing is loaded.
  function appendSafeText(parent, text) {
    const src = String(text == null ? '' : text);
    if (window.bashyLinkText) return window.bashyLinkText(parent, src);
    parent.append(document.createTextNode(src));
  }

  // Agents answer in Markdown. markdown-it draws it with HTML switched off, so a
  // tag in an answer is shown and never runs; no image is loaded. Its links and
  // the addresses in its text then go through the same shared function.
  // Where the library is not there, the text is shown plain.
  const markdown = window.bashyLinkDrawn && window.markdownit?.({html: false, linkify: false, breaks: true}).disable('image');
  if (markdown) markdown.validateLink = url => !!window.bashyLinkTarget(url);

  function appendAnswer(parent, text) {
    if (!markdown) return appendSafeText(parent, text);
    const drawn = el('template');
    drawn.innerHTML = markdown.render(String(text)).trim();
    window.bashyLinkDrawn(drawn.content);
    parent.classList.add('tc-answer');
    parent.append(drawn.content);
  }


  const preference = 'today.computer.' + account;
  const computer = el('select', {
    id: 'today-chat-computer'
  });
  const computerLabel = el('label', {}, 'Computer ', computer);
  computerLabel.hidden = true;
  to.append(computerLabel);
  // The assistant is chosen on the Team page. The list only points there.
  const teamLink = el('a', {class: 'tc-team-link', href: '/team/'}, 'Change your assistant');
  function assistantAction() {
    teamLink.remove();
    if (sprintPicker || account || view.phone || !view.can_start) return;
    teamLink.textContent = view.needs_assistant ? 'Choose your assistant' : 'Change your assistant';
    const own = agents.find(a => a.seats.includes('assistant'));
    const row = own && [...people.children].find(r => r.dataset.agent === own.id);
    const conv = people.querySelector('.tc-room-heading');
    if (row) row.after(teamLink);
    else if (conv) conv.before(teamLink);
    else people.append(teamLink);
  }
  let machine = '',
    active = '',
    view = {},
    members = [], background = [],
    chain = [],
    agents = [],
    timer, epoch = 0,
    rendered = '',
    pending = null;
  // Unsent words, one text per agent, kept in this browser tab so that leaving
  // the page does not lose them.
  const drafts = (() => {
    const memory = new Map(), name = k => 'today.draft.' + account + '.' + k;
    const writing = () => 'today.writing.' + account + '.' + machine;
    return {
      get(k) {
        try {
          return sessionStorage.getItem(name(k)) ?? memory.get(k)
        } catch {
          return memory.get(k)
        }
      },
      set(k, text) {
        memory.set(k, text);
        try {
          if (text) sessionStorage.setItem(name(k), text);
          else sessionStorage.removeItem(name(k));
        } catch {}
      },
      // Words typed before the computer or the agent was known.
      move(from) {
        const text = this.get(from);
        if (!text || from === key()) return;
        this.set(from, '');
        const own = this.get(key());
        // A queued message is on its way; add only words that are not.
        if (own && pending?.auto && pending.text === text) return;
        this.write(own ? own + '\n' + text : text);
      },
      // The agent being written to is the one to come back to.
      write(text) {
        const dk = activeDraftKey();
        this.set(dk, text);
        if (dk === key()) {
          try {
            if (text && active) sessionStorage.setItem(writing(), active);
            else sessionStorage.removeItem(writing());
          } catch {}
        }
      },
      agent() {
        let id;
        try {
          id = sessionStorage.getItem(writing())
        } catch {}
        return id && agents.find(a => a.id === id)
      }
    }
  })();
  // Sprint follows a role. Team can pin a specific launch or an idle member.
  const opening = 'today.open.' + account;
  let wanted = '', fresh = '', preview;
  try {
    wanted = new URLSearchParams(location.search).get('seat') || sessionStorage.getItem(opening) || '';
    if (!seatName.test(wanted)) wanted = '';
    if (wanted) sessionStorage.setItem(opening, wanted);
  } catch {}
  function openWanted(focus = false) {
    const [role, number] = wanted.split(':');
    // A member's entry in the list can be its background work only. The session
    // that takes messages goes first.
    const a = role === 'member' && agents.find(a => a.running && (a.id === number || a.member_key === number)) || agents.find(a => role === 'window' ?
      a.session_key === number || a.one_shot && a.window === number : role === "member" ? a.id === number : a.seats.includes(wanted));
    wanted = '';
    try { sessionStorage.removeItem(opening) } catch {}
    if (a) {
      choose(a, focus);
      if (role === 'member' && !a.running && !a.busy && view.can_start && !account) showIdle(a);
      if (role === 'window' && !account) {
        fetch('/api/team?preview=' + number, {cache:'no-store'}).then(r => r.ok ? r.json() : null)
          .then(data => {
            if (!data?.lines || current()?.id !== a.id) return;
            preview = {key:number, lines:data.lines};
            draw();
          }).catch(() => {});
      }
    } else if (role === 'window' || role === 'member') {
      unavailable('This session is no longer available.');
    }
    else {
      if (agents.length && !active) choose(drafts.agent() || agents[0], false);
      status('Sprint ' + number + ' has no ' + role + ' to chat with here.');
    }
  }
  const seen = new Map();
  // Unread conversations as the server keeps them (8c3ab167de1b): the same on
  // every device of the owner; opening one clears it there. For every
  // conversation in the last successful list the server's mark decides; the
  // page's own reply count only for chats outside it.
  let unreadOnServer = new Set(), knownOnServer = new Set();
  // The one ID of a direct chat: the one the server's list names it by.
  const directID = a => {
    if (!a) return '';
    const ids = [a.agent_key, a.session_key].filter(Boolean).map(k => 'direct:' + k);
    return ids.find(id => knownOnServer.has(id)) || ids[0] || '';
  };
  const onServer = a => knownOnServer.has(directID(a));
  const directUnread = a => onServer(a) ? unreadOnServer.has(directID(a)) : replies(a) > seen.get(a.id);
  function markConversationRead(id) {
    if (!id || !unreadOnServer.has(id) || !canUseLocalRooms()) return;
    unreadOnServer.delete(id);
    fetch('/api/today/conversations/read', {method: 'POST', credentials: 'same-origin',
      headers: {'Content-Type': 'application/json'}, body: JSON.stringify({id})}).catch(() => {});
  }
  const replies = a => historyFor(a).filter(m => m.role !== 'owner').length;
  const failures = new Map();
  const key = () => JSON.stringify([machine, active]);
  const storageKey = () => 'today.pending.' + account + '.' + machine;

  // Local rooms (Chatmail first cut: local owner only, never hosted or phone).
  const DAY_MS = 24 * 60 * 60 * 1000;
  const freshGroupNoticeText = 'A running agent answers with what it already knows; an offline agent starts fresh. Your private 1:1 chats are not copied in. Agents here read and answer. To have work done, write to one agent.';
  const ccChipTitle = 'Gets the conversation when you add it under To';
  const roomStorageKey = () => 'today.room.' + account;
  let roomMode = ''; // '' | 'compose' | 'room'
  let composeTo = [], composeCc = [];
  let activeRoom = null, priorRoom = null, roomEvents = [], openRooms = [];
  let roomRecipientsOpen = false;
  let recipientsSig = '', roomTitleSig = '';
  let roomWS = null, roomReconnect = null, roomWSEpoch = 0;
  let savedRoomID = '';
  // A conversation chosen in Messages (A-265): today/?conversation=ID. The
  // ID alone grants nothing; the owner's list is checked again at open.
  let wantedConversation = '';
  try {
    const params = new URLSearchParams(location.search);
    if (!account) wantedConversation = params.get('conversation') || '';
    if (params.has('conversation')) {
      params.delete('conversation');
      const rest = params.toString();
      history.replaceState(null, '', location.pathname + (rest ? '?' + rest : '') + location.hash);
    }
  } catch {}
  async function openConversation(id, signal) {
    const res = await fetch('/api/today/conversations/open?id=' + encodeURIComponent(id), {cache: 'no-store', credentials: 'same-origin',
      signal: chatSignal(READ_TIMEOUT_MS, signal)}).catch(() => null);
    const body = res?.ok ? await res.json().catch(() => null) : null;
    const c = body?.conversation;
    if (!c) return status('This conversation is not available.'), false;
    if (c.kind === 'group') {
      // The durable room ID, never a reusable room number.
      const room = await fetchRoom(c.room, signal);
      if (!room) return status('This conversation is not available.'), false;
      setBack(null);
      openRoom({...room, title: c.title}, {restore: true});
      return true;
    }
    const a = agents.find(x => x.agent_key === c.agent_key || x.session_key === c.agent_key);
    if (!a || c.closed) return status('This conversation is closed. Read it in Messages.'), false;
    setBack(null);
    markConversationRead(c.id);
    choose(a, false);
    return true;
  }
  // The way back is per tab, like the open room: {id, title} of the
  // meeting a participant name was tapped in. It survives a reload and
  // goes when the owner chooses an agent or a conversation by hand.
  const backStorageKey = () => 'today.back.' + account;
  let backTo = null;
  try {
    const saved = JSON.parse(sessionStorage.getItem(backStorageKey()) || 'null');
    if (saved && typeof saved.id === 'string' && saved.id) backTo = {id: saved.id, title: String(saved.title || '')};
  } catch {}
  function shortTitle(text, max = 60) {
    const t = String(text || '').replace(/\s+/g, ' ').trim();
    return t.length > max ? t.slice(0, max - 1).trimEnd() + '…' : t;
  }
  // A meeting is ended when closed or abandoned (A-266): read-only, marked
  // closed, no composer. Its own status stays as it is.
  const roomEnded = room => room?.status === 'closed' || room?.status === 'abandoned';
  // The owner's renamed titles, by durable room ID, from the one record
  // behind Messages (A-263); nothing is kept in the page. A room without a
  // local title keeps its automatic one (meetingTitle).
  // A read that fails, ends by time or stops halfway keeps the last good
  // titles and marks; only a true 401/403 clears them.
  let lastTitles = new Map();
  async function ownerRoomTitles(signal) {
    if (!canUseLocalRooms()) return new Map();
    const res = await fetch('/api/today/conversations', {cache: 'no-store', credentials: 'same-origin',
      signal: chatSignal(READ_TIMEOUT_MS, signal)}).catch(() => null);
    if (res?.status === 401 || res?.status === 403) {
      lastTitles = new Map();
      unreadOnServer = new Set(), knownOnServer = new Set();
      return lastTitles;
    }
    const body = res?.ok ? await res.json().catch(() => null) : null;
    const list = Array.isArray(body?.conversations) ? body.conversations : null;
    if (list) {
      const titles = new Map(), unread = new Set(), known = new Set();
      for (const c of list) {
        if (c?.kind === 'group' && c.room && c.renamed && c.title) titles.set(c.room, String(c.title));
        if (c?.id) known.add(String(c.id));
        if (c?.unread && c.id) unread.add(String(c.id));
      }
      lastTitles = titles;
      unreadOnServer = unread, knownOnServer = known;
    }
    readShown();
    return lastTitles;
  }
  // What is open now, on a page the owner can see, is read now: the open
  // group, or the direct chat shown, also the one shown when the page loads.
  function readShown() {
    if (document.hidden || slot.hidden) return;
    if (roomMode === 'room' && activeRoom?.id) markConversationRead('group:' + activeRoom.id);
    else if (!roomMode && !ended && current()) markConversationRead(directID(current()));
  }
  document.addEventListener('visibilitychange', readShown);
  const titledRoom = (room, titles) => room && {...room, title: titles.get(room.id) || ''};
  function meetingTitle(room, events = []) {
    if (!room) return 'Conversation';
    if (room.title) return shortTitle(room.title);
    const first = events.find(ev => ev && ev.text && (ev.kind === 'human' || ev.role === 'owner' ||
      (ev.kind === 'message' && room.human && ev.speaker === room.human)));
    return shortTitle(first?.text) || recipientSummary(room.chat_to, room.chat_cc) || shortTitle(room.topic) || 'Conversation';
  }
  function setBack(next) {
    backTo = next && next.id ? {id: next.id, title: next.title || ''} : null;
    try {
      if (backTo) sessionStorage.setItem(backStorageKey(), JSON.stringify(backTo));
      else sessionStorage.removeItem(backStorageKey());
    } catch {}
    drawBack();
  }
  function drawBack() {
    const show = !!backTo && canUseLocalRooms() && !roomMode;
    backBar.hidden = !show;
    // A title renamed since the tap wins over the one kept for the tab.
    const renamed = show ? openRooms.find(r => r.id === backTo.id)?.title : '';
    backTitle.textContent = show ? (renamed && shortTitle(renamed)) || backTo.title || 'Conversation' : '';
    backTitle.title = backTitle.textContent;
  }
  async function fetchRoom(id, signal) {
    const known = openRooms.find(r => r.id === id);
    if (known) return known;
    const res = await fetch('/meet/api/rooms/' + encodeURIComponent(id), {cache: 'no-store', credentials: 'same-origin',
      signal: chatSignal(READ_TIMEOUT_MS, signal)}).catch(() => null);
    if (!res?.ok) return null;
    const body = await res.json().catch(() => null);
    const room = body?.state || (body?.id ? body : null);
    return room?.id === id ? titledRoom(room, await ownerRoomTitles(signal)) : null;
  }
  backButton.onclick = async () => {
    const target = backTo;
    if (!target || agent.disabled) return;
    const room = await fetchRoom(target.id);
    if (backTo !== target) return;
    if (!room) {
      setBack(null);
      return status('This meeting is no longer available.');
    }
    openRoom(room, {focus: true});
  };
  try {
    if (!account && !wanted) savedRoomID = sessionStorage.getItem(roomStorageKey()) || '';
  } catch {}

  const roomDraftKey = id => JSON.stringify([machine, 'room:' + id]);
  const composeDraftKey = () => JSON.stringify([machine, 'compose']);
  const isGroupCompose = () => roomMode === 'compose' && (composeTo.length > 1 || composeCc.length > 0);
  const isFreshCompose = () => roomMode === 'compose';
  function activeDraftKey() {
    if (roomMode === 'room' && activeRoom?.id) return roomDraftKey(activeRoom.id);
    if (isFreshCompose()) return composeDraftKey();
    return key();
  }
  function saveCurrentDraft() {
    drafts.set(activeDraftKey(), input.value);
  }
  // The server says what this request may do with the owner's
  // conversations (A-267): chat_read shows the list, groups and the way
  // back; chat_write also the composer, new group and rename. The owner's
  // computer and the directly paired phone use the same page.
  let teamDenied = false;
  function canUseLocalRooms() {
    return !account && !!view.chat_read;
  }
  function canWriteRooms() {
    return canUseLocalRooms() && !!view.chat_write;
  }
  function canWriteDirect() {
    // A paired phone with only the chat read right reads direct chat too,
    // without a composer (A-267). Other callers keep direct messaging.
    return !(!account && !!view.phone && !!view.chat_read && !view.chat_write);
  }
  // A-268: access ended while the page is open (the phone or its right was
  // removed, or the owner signed out). The room stream ends and titles and
  // messages leave the page; nothing is kept for later.
  function dropConversations() {
    closeRoomSocket();
    roomMode = '';
    activeRoom = priorRoom = null;
    roomEvents = [];
    openRooms = [];
    lastTitles = new Map();
    wantedConversation = savedRoomID = '';
    try { sessionStorage.removeItem(roomStorageKey()); } catch {}
    view = {};
    agents = [];
    active = '';
    ended = null;
    teamDenied = false;
    members = background = chain = [];
    setBack(null);
    renderRecipientsBar();
    people.replaceChildren();
    list.replaceChildren();
    historyBar.hidden = true;
    historyBar.replaceChildren();
    rendered = roomTitleSig = '';
    agent.textContent = 'Assistant';
    input.value = '';
    replying.onclick();
    form.hidden = true;
    newMsgBtn.hidden = true;
    phoneHint.hidden = true;
    teamHint.hidden = true;
    launch.hidden = true;
    availability.hidden = true;
    showBadge(null);
    closeViewer();
    closeMenus();
  }
  function teamMembers() {
    const out = [], seenNames = new Set();
    for (const m of members || []) {
      const name = String(m?.name || '').trim();
      if (!name) continue;
      if (String(m?.tool || '').trim().toLowerCase() === 'opencode') continue;
      const low = name.toLowerCase();
      if (seenNames.has(low)) continue;
      seenNames.add(low);
      out.push({name, nick: String(m?.nick || name)});
    }
    return out;
  }
  function uniqueNames(list) {
    const out = [], seenNames = new Set();
    for (const raw of list || []) {
      const name = String(raw || '').trim();
      if (!name) continue;
      const low = name.toLowerCase();
      if (seenNames.has(low)) continue;
      seenNames.add(low);
      out.push(name);
    }
    return out;
  }
  function canonMemberName(raw) {
    const low = String(raw || '').trim().toLowerCase();
    return teamMembers().find(m => m.name.toLowerCase() === low)?.name || String(raw || '').trim();
  }
  function teamDisplayName(name) {
    const low = String(name || '').trim().toLowerCase();
    if (!low) return '';
    const m = (members || []).find(x => String(x?.name || '').toLowerCase() === low);
    if (m) return m.nick || m.name;
    const a = (agents || []).find(x => String(x?.memberName || x?.name || '').toLowerCase() === low);
    if (a) return a.nick || a.name;
    return String(name);
  }
  function findAgentByMember(name) {
    const low = String(name || '').trim().toLowerCase();
    if (!low) return null;
    return agents.find(a => String(a.memberName || '').toLowerCase() === low) ||
      agents.find(a => String(a.name || '').toLowerCase() === low) ||
      agents.find(a => String(a.nick || '').toLowerCase() === low) || null;
  }
  function isCcOnly(room, speaker) {
    const low = String(speaker || '').trim().toLowerCase();
    if (!low || !room) return false;
    const inTo = (room.chat_to || []).some(n => String(n).toLowerCase() === low);
    if (inTo) return false;
    return (room.chat_cc || []).some(n => String(n).toLowerCase() === low);
  }
  function roomPendingWriters(room, events) {
    if (!room || roomEnded(room)) return [];
    const idx = events.findLastIndex(e => e?.kind === 'human');
    if (idx < 0) return [];
    const at = postedAt(events[idx]);
    if (at && Date.now() - at.getTime() > 20 * 60 * 1000) return [];
    const ev = events[idx], msgID = ev.id || '';
    const tail = events.slice(idx + 1);
    const raw = [ev.to, ...(Array.isArray(ev.also_to) ? ev.also_to : [])].filter(Boolean);
    const to = new Set((raw.length ? raw : room.chat_to || []).map(n => String(n).toLowerCase()));
    const toList = uniqueNames(room.chat_to || []).filter(n => to.has(n.toLowerCase()));
    const done = new Set();
    const deliveryState = new Map();
    for (const e of tail) {
      if (!e) continue;
      if (msgID && e.reply_to && e.reply_to !== msgID) continue;
      if (e.kind === 'note') {
        const txt = String(e.text || '').trim();
        const m = txt.match(/^(.*?)\s+did not answer\b/i);
        if (m) {
          for (const part of m[1].split(',')) {
            const p = part.trim().toLowerCase();
            if (!p) continue;
            for (const n of toList) {
              if (n.toLowerCase() === p || teamDisplayName(n).toLowerCase() === p) done.add(n.toLowerCase());
            }
          }
        } else if (txt) {
          return [];
        }
        continue;
      }
      const sp = String(e.speaker || '').toLowerCase();
      if (!sp) continue;
      if (e.kind === 'delivery') {
        if (['failed', 'error', 'timeout', 'stopped'].includes(e.status)) {
          done.add(sp);
        } else if (e.status === 'queued' || e.status === 'unconfirmed' || e.status === 'delivered') {
          deliveryState.set(sp, e.status);
        }
        continue;
      }
      if (e.kind === 'turn' || e.kind === 'agent-mail' ||
        (e.kind === 'message' && e.role !== 'owner' && e.speaker !== room.human)) {
        done.add(sp);
      }
    }
    return toList
      .filter(n => !done.has(n.toLowerCase()))
      .map(n => ({name: n, state: deliveryState.get(n.toLowerCase()) || 'writing'}));
  }
  function roomWriters(room, events) {
    return roomPendingWriters(room, events).map(w => w.name);
  }
  function formatRoomPending(items) {
    const writing = items.filter(x => x.state === 'writing' || x.state === 'delivered').map(x => teamDisplayName(x.name));
    const queued = items.filter(x => x.state === 'queued').map(x => teamDisplayName(x.name));
    const unconfirmed = items.filter(x => x.state === 'unconfirmed').map(x => teamDisplayName(x.name));
    const parts = [];
    if (writing.length) parts.push(writing.join(', ') + (writing.length > 1 ? ' are writing…' : ' is writing…'));
    if (queued.length) parts.push(queued.join(', ') + ' queued');
    if (unconfirmed.length) parts.push(unconfirmed.join(', ') + ' handed over (unconfirmed)');
    return parts.join('; ');
  }
  function roomTopic(toList) {
    const names = uniqueNames(toList).map(teamDisplayName);
    if (names.length === 2) return names[0] + ' and ' + names[1];
    return names.join(', ') || 'Conversation';
  }
  function recipientSummary(toList, ccList) {
    const toClean = uniqueNames(toList || []);
    const toSet = new Set(toClean.map(n => n.toLowerCase()));
    const ccClean = uniqueNames(ccList || []).filter(n => !toSet.has(n.toLowerCase()));
    const toPart = toClean.map(teamDisplayName).join(', ');
    const ccPart = ccClean.map(teamDisplayName).join(', ');
    if (toPart && ccPart) return toPart + ' · Cc ' + ccPart;
    if (ccPart) return 'Cc ' + ccPart;
    return toPart;
  }
  function roomEventSig(ev) {
    return [ev.id || '', ev.reply_to || '', ev.kind || '', ev.speaker || '', ev.to || '', (ev.also_to || []).join(','), ev.text || '', ev.ts || '', ev.status || ''].join('\u0000');
  }
  function appendRoomEvent(ev) {
    if (!ev || typeof ev !== 'object') return;
    const sig = roomEventSig(ev);
    if (roomEvents.some(x => roomEventSig(x) === sig)) return;
    if (!ev._fromPost && ev.kind === 'human') {
      const idx = roomEvents.findIndex(x => x._fromPost && x.kind === 'human' && x.text === ev.text);
      if (idx >= 0) {
        roomEvents[idx] = ev;
        return;
      }
    }
    roomEvents.push(ev);
  }
  function mergeReplayEvents(replay) {
    const merged = [...replay];
    for (const ev of roomEvents) {
      if (!ev._fromPost) continue;
      const matched = merged.some(x => x.kind === ev.kind && x.text === ev.text);
      if (!matched) merged.push(ev);
    }
    roomEvents = merged;
  }
  function closeRoomSocket() {
    roomWSEpoch++;
    if (roomReconnect) { clearTimeout(roomReconnect); roomReconnect = null; }
    if (roomWS) {
      roomWS.onopen = roomWS.onmessage = roomWS.onclose = roomWS.onerror = null;
      try { roomWS.close(); } catch {}
      roomWS = null;
    }
  }
  function connectRoomSocket(id) {
    closeRoomSocket();
    if (!id || !canUseLocalRooms() || typeof WebSocket === 'undefined') return;
    const gen = roomWSEpoch;
    const proto = location.protocol === 'https:' ? 'wss://' : 'ws://';
    const wsURL = proto + location.host + '/meet/observe?room=' + encodeURIComponent(id);
    let replay = [], replaying = true;
    try {
      const ws = new WebSocket(wsURL);
      roomWS = ws;
      ws.onmessage = e => {
        if (gen !== roomWSEpoch || roomMode !== 'room' || activeRoom?.id !== id) return;
        let frame;
        try { frame = JSON.parse(e.data); } catch { return; }
        if (frame.kind === 'info' && frame.data) {
          activeRoom = {...activeRoom, ...frame.data, id: frame.data.id || id};
          openRooms = [activeRoom, ...openRooms.filter(r => r.id !== activeRoom.id)];
          if (people.hidden) renderAgents();
          drawRoom();
        } else if (frame.kind === 'event' && frame.data) {
          if (replaying) replay.push(frame.data);
          else {
            appendRoomEvent(frame.data);
            drawRoom();
          }
        } else if (frame.kind === 'history-end') {
          replaying = false;
          mergeReplayEvents(replay);
          drawRoom();
        }
      };
      ws.onclose = () => {
        if (gen !== roomWSEpoch || roomMode !== 'room' || activeRoom?.id !== id) return;
        roomWS = null;
        // The server ends the stream when access ends (A-268): ask again now.
        load();
        roomReconnect = setTimeout(() => {
          if (gen === roomWSEpoch && roomMode === 'room' && activeRoom?.id === id && !document.hidden && !slot.hidden) {
            connectRoomSocket(id);
          }
        }, 2000);
      };
      ws.onerror = () => {};
    } catch {}
  }
  window.addEventListener('pagehide', closeRoomSocket);

  let olderHistoryKey = '';
  let lastHistoryMode = '';
  function historyScopeKey() {
    if (roomMode === 'room' && activeRoom?.id) return roomDraftKey(activeRoom.id);
    if (isFreshCompose()) return '';
    return key();
  }
  function renderHistoryBar(olderCount, showingOlder = false) {
    const inRoom = roomMode === 'room' && !!activeRoom?.id;
    if (account || isFreshCompose() || (inRoom && olderCount <= 0 && !showingOlder)) {
      historyBar.hidden = true;
      historyBar.replaceChildren();
      delete historyBar.dataset.state;
      if (isFreshCompose()) {
        olderHistoryKey = '';
        lastHistoryMode = roomMode;
      }
      return;
    }
    historyBar.hidden = false;
    const barState = (inRoom ? 'room:' : 'dm:') + (showingOlder ? 'all:' : 'day:') + (olderCount > 0 ? 'has' : 'none');
    if (historyBar.dataset.state === barState) return;
    historyBar.dataset.state = barState;
    const toggle = el('button', {
      type: 'button',
      class: 'tc-messages-link',
      'aria-pressed': String(showingOlder)
    }, showingOlder ? 'Back to last 24 hours' : 'Earlier messages');
    toggle.onclick = () => {
      const scope = historyScopeKey();
      if (!scope) return;
      olderHistoryKey = showingOlder ? '' : scope;
      draw();
    };
    if (showingOlder) {
      historyBar.replaceChildren(el('span', {}, olderCount > 0 ? 'Showing earlier messages' : 'No earlier messages'), toggle);
    } else if (olderCount > 0) {
      historyBar.replaceChildren(el('span', {}, 'Showing last 24 hours'), toggle);
    } else {
      historyBar.replaceChildren(el('span', {}, 'Last 24 hours'), toggle);
    }
  }

  function enterCompose(fromExistingRoom = false) {
    const eligibleMembers = teamMembers();
    if (!canWriteRooms() || eligibleMembers.length < 2) return;
    setBack(null);
    saveCurrentDraft();
    closeRoomSocket();
    closeViewer();
    closeMenus();
    replying.onclick();
    launch.hidden = true;
    availability.hidden = true;
    notice.replaceChildren();
    const cur = current();
    const rawCurCanon = !fromExistingRoom && cur ? (cur.memberName || eligibleMembers.find(m => m.name === cur.name || m.nick === cur.nick)?.name || '') : '';
    const curCanon = rawCurCanon && String(cur?.tool || '').trim().toLowerCase() !== 'opencode' &&
      eligibleMembers.some(m => m.name.toLowerCase() === rawCurCanon.toLowerCase()) ? rawCurCanon : '';
    priorRoom = fromExistingRoom && activeRoom?.id ? {...activeRoom} : null;
    roomRecipientsOpen = false;
    roomMode = 'compose';
    activeRoom = null;
    roomEvents = [];
    try { sessionStorage.removeItem(roomStorageKey()); } catch {}
    composeTo = curCanon ? [curCanon] : [];
    composeCc = [];
    drafts.set(composeDraftKey(), '');
    input.value = '';
    newMsgBtn.setAttribute('aria-expanded', 'true');
    rendered = '';
    list.replaceChildren();
    if (people.hidden) renderAgents();
    drawRoom();
  }

  function exitComposeToDirect(targetAgent) {
    drafts.set(composeDraftKey(), '');
    priorRoom = null;
    roomRecipientsOpen = false;
    roomMode = '';
    composeTo = [];
    composeCc = [];
    recipients.hidden = true;
    recipientsSig = '';
    newMsgBtn.setAttribute('aria-expanded', 'false');
    const a = targetAgent || current() || agents[0];
    if (people.hidden) renderAgents();
    if (a) {
      if (a.id !== active) choose(a, false);
      else {
        input.value = drafts.get(key()) || '';
        rendered = '';
        if (a.busy || a.stopped) {
          send.disabled = true;
          start = null;
        } else if (a.seat && fresh !== active) {
          launch.hidden = true;
          send.disabled = false;
        } else if (launch.hidden) {
          prepareStart(a).catch(() => { if (active === a.id) unavailable('Could not load sprints.'); });
        }
        draw();
      }
    }
  }

  function updateComposeRoster(nextTo, nextCc) {
    drafts.set(composeDraftKey(), input.value);
    composeTo = uniqueNames(nextTo.map(canonMemberName));
    const toSet = new Set(composeTo.map(n => n.toLowerCase()));
    composeCc = uniqueNames(nextCc.map(canonMemberName)).filter(n => !toSet.has(n.toLowerCase()));
    drawRoom();
  }

  function openRoom(room, opts = {}) {
    if (!room?.id || !canUseLocalRooms()) return;
    if (!opts.restore) saveCurrentDraft();
    closeViewer();
    closeMenus();
    replying.onclick();
    launch.hidden = true;
    availability.hidden = true;
    notice.replaceChildren();
    priorRoom = null;
    roomRecipientsOpen = false;
    roomMode = 'room';
    activeRoom = {...room};
    markConversationRead('group:' + room.id);
    setBack(null);
    roomEvents = [];
    rendered = '';
    list.replaceChildren();
    try { sessionStorage.setItem(roomStorageKey(), activeRoom.id); } catch {}
    newMsgBtn.setAttribute('aria-expanded', 'false');
    input.value = drafts.get(roomDraftKey(activeRoom.id)) || '';
    connectRoomSocket(activeRoom.id);
    if (people.hidden) renderAgents();
    drawRoom();
    if (opts.focus) input.focus({preventScroll: true});
  }

  // A participant name in an open room is a button (A-252): it opens that
  // agent's existing direct chat with Terminal selected through the same
  // openWaitingTerminal a wait uses. The Terminal tab's own rules decide:
  // no screen gives the existing explanation, a seat without watch opens
  // nothing. Both the collapsed line and the expanded chips use small
  // name buttons beside a separate expansion arrow, with no duplicate names.
  function participantButton(name) {
    const nick = teamDisplayName(name);
    const open = el('button', {
      type: 'button',
      class: 'tc-chip-name',
      'data-member': name,
      'aria-label': 'Open ' + nick + "'s chat with Terminal"
    }, nick);
    open.onclick = () => {
      const a = findAgentByMember(name);
      if (a && roomMode === 'room' && activeRoom?.id) setBack({id: activeRoom.id, title: meetingTitle(activeRoom, roomEvents)});
      openWaitingTerminal(a);
    };
    return open;
  }

  function participantChip(name, cc) {
    const attrs = {
      class: 'tc-chip ' + (cc ? 'tc-chip-cc' : 'tc-chip-to'),
      'data-member': name
    };
    if (cc) attrs.title = ccChipTitle;
    const chip = el('span', attrs, participantButton(name));
    if (cc) chip.append(' (no answer)');
    return chip;
  }

  function participantSummary(chatTo, chatCc) {
    const span = el('span', {class: 'tc-rcpt-summary'});
    chatTo.forEach((n, i) => {
      if (i > 0) span.append(', ');
      span.append(participantButton(n));
    });
    if (chatCc.length) {
      if (chatTo.length) span.append(' · Cc ');
      else span.append('Cc ');
      chatCc.forEach((n, i) => {
        if (i > 0) span.append(', ');
        span.append(participantButton(n));
      });
    }
    return span;
  }

  function renderRecipientsBar() {
    if (!canUseLocalRooms() || !roomMode) {
      recipients.hidden = true;
      recipients.replaceChildren();
      recipientsSig = '';
      return;
    }
    recipients.hidden = false;
    if (roomMode === 'compose') {
      const allMembers = teamMembers();
      const sig = JSON.stringify(['compose', composeTo, composeCc, allMembers]);
      if (recipientsSig === sig) return;
      recipientsSig = sig;
      recipients.replaceChildren();
      const toSet = new Set(composeTo.map(n => n.toLowerCase()));
      const ccSet = new Set(composeCc.map(n => n.toLowerCase()));

      const toRow = el('div', {class: 'tc-rcpt-row', 'data-rcpt': 'to'}, el('span', {class: 'tc-rcpt-label'}, 'To'));
      for (const name of composeTo) {
        const nick = teamDisplayName(name);
        const rm = el('button', {type: 'button', 'aria-label': 'Remove ' + nick + ' from To'}, '×');
        rm.onclick = () => updateComposeRoster(composeTo.filter(n => n !== name), composeCc);
        toRow.append(el('span', {class: 'tc-chip tc-chip-to', 'data-member': name}, nick, rm));
      }
      const toOptions = allMembers.filter(m => !toSet.has(m.name.toLowerCase()));
      if (toOptions.length) {
        const sel = el('select', {id: 'today-chat-add-to', class: 'tc-rcpt-select', 'aria-label': 'Add to To'},
          new Option('+ Add To', ''), ...toOptions.map(m => new Option(m.nick, m.name)));
        sel.onchange = () => {
          if (!sel.value) return;
          updateComposeRoster([...composeTo, sel.value], composeCc.filter(n => n.toLowerCase() !== sel.value.toLowerCase()));
        };
        toRow.append(sel);
      }

      const ccRow = el('div', {class: 'tc-rcpt-row', 'data-rcpt': 'cc'}, el('span', {class: 'tc-rcpt-label'}, 'Cc'));
      for (const name of composeCc) {
        const nick = teamDisplayName(name);
        const rm = el('button', {type: 'button', 'aria-label': 'Remove ' + nick + ' from Cc'}, '×');
        rm.onclick = () => updateComposeRoster(composeTo, composeCc.filter(n => n !== name));
        ccRow.append(el('span', {class: 'tc-chip tc-chip-cc', 'data-member': name, title: ccChipTitle}, nick + ' (no answer)', rm));
      }
      const ccOptions = allMembers.filter(m => !toSet.has(m.name.toLowerCase()) && !ccSet.has(m.name.toLowerCase()));
      if (ccOptions.length) {
        const sel = el('select', {id: 'today-chat-add-cc', class: 'tc-rcpt-select', 'aria-label': 'Add to Cc'},
          new Option('+ Add Cc', ''), ...ccOptions.map(m => new Option(m.nick, m.name)));
        sel.onchange = () => {
          if (!sel.value) return;
          updateComposeRoster(composeTo, [...composeCc, sel.value]);
        };
        ccRow.append(sel);
      }

      recipients.append(toRow, ccRow);
      return;
    }

    if (roomMode === 'room' && activeRoom) {
      const chatTo = uniqueNames(activeRoom.chat_to || []);
      const chatCc = uniqueNames(activeRoom.chat_cc || []).filter(n => !chatTo.some(t => t.toLowerCase() === n.toLowerCase()));
      const summary = recipientSummary(chatTo, chatCc);
      const sig = JSON.stringify(['room', activeRoom.id, summary, chatTo.map(teamDisplayName), chatCc.map(teamDisplayName), roomRecipientsOpen]);
      if (recipientsSig === sig) return;
      recipientsSig = sig;
      recipients.replaceChildren();
      const toggleLabel = roomRecipientsOpen ? 'Hide recipients' : 'Show recipients';
      const toggleBtn = el('button', {
        type: 'button',
        id: 'today-chat-recipients-toggle',
        class: 'tc-rcpt-toggle',
        'aria-expanded': String(roomRecipientsOpen),
        'aria-label': toggleLabel,
        title: toggleLabel
      });
      toggleBtn.onclick = () => {
        const keepBottom = listAtBottom;
        roomRecipientsOpen = !roomRecipientsOpen;
        renderRecipientsBar();
        if (keepBottom) scrollListToBottom();
      };
      const bar = el('div', {class: 'tc-rcpt-bar' + (roomRecipientsOpen ? ' tc-rcpt-open' : '')});
      if (roomRecipientsOpen) {
        const hiddenSummary = el('span', {class: 'tc-rcpt-summary'}, summary);
        hiddenSummary.hidden = true;
        const rows = el('div', {class: 'tc-rcpt-rows'});
        rows.append(el('div', {class: 'tc-rcpt-row', 'data-rcpt': 'to'}, el('span', {class: 'tc-rcpt-label'}, 'To'),
          ...chatTo.map(n => participantChip(n, false))));
        if (chatCc.length) {
          rows.append(el('div', {class: 'tc-rcpt-row', 'data-rcpt': 'cc'}, el('span', {class: 'tc-rcpt-label'}, 'Cc'),
            ...chatCc.map(n => participantChip(n, true))));
        }
        bar.append(hiddenSummary, rows, toggleBtn);
      } else {
        bar.append(participantSummary(chatTo, chatCc), toggleBtn);
      }
      recipients.append(bar);
    }
  }

  // @name in a group (A-274), as the computer reads it: an @ that does not
  // follow a letter, digit or address character (so no e-mail address), a
  // To member by agent id or the name people see, in any case. A name that
  // is no one, or more than one, stays text and the page says so once,
  // before sending, with who the message goes to. It never blocks sending.
  const mentionRe = /(?:^|[^\p{L}\p{N}_.@+\-/])@([\p{L}\p{N}][\p{L}\p{N}_.\-]*)/gu;
  function joinNames(names) {
    return names.length < 2 ? names.join('') : names.slice(0, -1).join(', ') + ' and ' + names[names.length - 1];
  }
  function mentionLine(text, toList) {
    const to = uniqueNames(toList || []);
    if (!to.length) return '';
    const low = x => String(x || '').trim().toLowerCase();
    const called = [], none = [], many = [], seen = new Set();
    for (const m of String(text || '').matchAll(mentionRe)) {
      const name = m[1].replace(/[.\-]+$/, '');
      if (!name || seen.has(low(name))) continue;
      seen.add(low(name));
      const hits = to.filter(p => low(p) === low(name) || low(teamDisplayName(p)) === low(name));
      if (hits.length === 1) { if (!called.includes(hits[0])) called.push(hits[0]); }
      else (hits.length ? many : none).push('@' + name);
    }
    if (!none.length && !many.length) return '';
    const parts = [];
    if (none.length) parts.push('No one here is called ' + none.join(' or ') + '.');
    if (many.length) parts.push('More than one here is called ' + many.join(' or ') + '.');
    parts.push('It goes to ' + joinNames((called.length ? called : to).map(teamDisplayName)) + '.');
    return parts.join(' ');
  }
  function drawMentionNote() {
    const to = roomMode === 'room' && activeRoom ? activeRoom.chat_to : isGroupCompose() ? composeTo : null;
    const line = to ? mentionLine(input.value, to) : '';
    if (mentionNote.textContent !== line) mentionNote.textContent = line;
    mentionNote.hidden = !line;
  }
  function drawRoom() {
    drawMentionNote();
    if (!canUseLocalRooms()) return;
    drawBack();
    newMsgBtn.hidden = !canWriteRooms() || teamMembers().length < 2;
    newMsgBtn.setAttribute('aria-expanded', String(roomMode === 'compose'));
    terminal.hidden = true;
    phoneHint.hidden = true;
    teamHint.hidden = !(view.phone && canWriteRooms() && teamDenied);
    launch.hidden = true;
    availability.hidden = true;
    showBadge(null);
    renderRecipientsBar();

    if (roomMode === 'compose') {
      renderHistoryBar(0, false);
      const toNames = composeTo.map(teamDisplayName);
      if (roomTitleSig !== 'compose') {
        roomTitleSig = 'compose';
        agent.replaceChildren(el('span', {class: 'tc-dot', title: 'draft', 'aria-label': 'draft'}),
          el('span', {class: 'tc-label'}, el('strong', {id: 'today-chat-title'}, 'Conversation'), ' ',
            el('small', {class: 'tc-state'}, 'draft')));
      }
      form.hidden = false;
      send.textContent = 'Send';
      send.disabled = composeTo.length === 0;
      input.placeholder = toNames.length ? 'Message ' + toNames.join(', ') : 'Choose a recipient in To';
      if (rendered !== 'compose') {
        const freshNotice = el('div', {class: 'tc-room-notice', id: 'today-chat-fresh-notice', role: 'note'},
          freshGroupNoticeText);
        list.replaceChildren(freshNotice);
        listAtBottom = true;
        rendered = 'compose';
      }
      return;
    }

    if (roomMode === 'room' && activeRoom) {
      const chatTo = uniqueNames(activeRoom.chat_to || []);
      const closed = roomEnded(activeRoom);
      const pending = roomPendingWriters(activeRoom, roomEvents);
      const state = closed ? 'closed' : pending.length ? formatRoomPending(pending) : 'open';
      const titleSig = 'room:' + state;
      if (roomTitleSig !== titleSig) {
        roomTitleSig = titleSig;
        agent.replaceChildren(el('span', {class: 'tc-dot' + (closed ? '' : ' live'), title: state, 'aria-label': state}),
          el('span', {class: 'tc-label'}, el('strong', {id: 'today-chat-title'}, 'Conversation'), ' ',
            el('small', {class: 'tc-state' + (pending.length ? ' tc-writing' : '')}, state)));
      }
      // Read right alone: the group reads, without a composer.
      form.hidden = closed || !canWriteRooms();
      send.textContent = 'Send';
      send.disabled = closed || !canWriteRooms();
      input.placeholder = chatTo.length ? 'Message ' + chatTo.map(teamDisplayName).join(', ') : 'Message';

      const roomKey = roomDraftKey(activeRoom.id);
      if (olderHistoryKey && olderHistoryKey !== roomKey) olderHistoryKey = '';
      lastHistoryMode = 'room';
      const allVisibleEvents = roomEvents.filter(ev => {
        if (!ev) return false;
        if (ev.kind === 'turn' || ev.kind === 'agent-mail') {
          if (isCcOnly(activeRoom, ev.speaker)) return false;
        }
        return true;
      });
      const cutoff = Date.now() - DAY_MS;
      let olderCount = 0;
      const recentEvents = allVisibleEvents.filter(ev => {
        const d = postedAt(ev);
        if (d && d.getTime() < cutoff) {
          olderCount++;
          return false;
        }
        return true;
      });
      const showingOlder = olderHistoryKey === roomKey;
      const visibleEvents = showingOlder ? allVisibleEvents : recentEvents;
      renderHistoryBar(olderCount, showingOlder);
      const hash = JSON.stringify(['room', activeRoom.id, activeRoom.status, chatTo, activeRoom.chat_cc || [], showingOlder, olderCount, visibleEvents]);
      if (rendered === hash) return;
      const bottom = !rendered || listAtBottom || list.scrollHeight - list.clientHeight - list.scrollTop < 80;
      rendered = hash;
      list.replaceChildren();
      if (!visibleEvents.length) {
        if (olderCount > 0) {
          list.append(el('div', {class: 'tc-empty'}, 'No messages in the last 24 hours.'));
        } else {
          list.append(el('div', {class: 'tc-room-notice', id: 'today-chat-fresh-notice', role: 'note'},
            freshGroupNoticeText));
        }
      }
      let lastDay = '';
      const seenTimes = new Map();
      for (const ev of visibleEvents) {
        if (ev.kind === 'delivery') continue;
        if ((ev.kind === 'turn' || ev.kind === 'agent-mail') &&
          ['stopped', 'error', 'timeout'].includes(ev.status) && !String(ev.text || '').trim()) continue;
        if (ev.kind === 'note') {
          const noteText = String(ev.text || '').trim();
          if (!noteText) continue;
          const noteEl = el('div', {class: 'tc-room-note', role: 'status'});
          appendSafeText(noteEl, noteText);
          list.append(noteEl);
          continue;
        }
        const own = ev.kind === 'human' || ev.role === 'owner' ||
          (ev.kind === 'message' && activeRoom.human && ev.speaker === activeRoom.human);
        const box = el('div', {class: 'tc-msg' + (own ? ' tc-owner' : '')});
        if (!own && ev.speaker) {
          box.append(el('div', {class: 'tc-speaker'}, teamDisplayName(ev.speaker)));
        }
        (own ? appendSafeText : appendAnswer)(box, ev.text || '');
        if (own) {
          const rawTo = [ev.to, ...(Array.isArray(ev.also_to) ? ev.also_to : [])].filter(Boolean);
          const addressees = uniqueNames(rawTo.length ? rawTo : chatTo).filter(n => !isCcOnly(activeRoom, n));
          if (addressees.length) {
            box.append(el('div', {class: 'tc-who tc-to-line'}, 'To ' + addressees.map(teamDisplayName).join(', ')));
          }
        } else if (['stopped', 'error', 'timeout'].includes(ev.status)) {
          box.append(el('div', {class: 'tc-who'}, 'Did not answer (' + ev.status + ')'));
        }
        const date = postedAt(ev);
        if (date) {
          if (date.toDateString() !== lastDay) list.append(el('div', {class: 'tc-day'}, dayName(date)));
          lastDay = date.toDateString();
          const posted = (own ? 'owner' : ev.speaker || 'agent') + ' ' + ev.ts;
          const nth = (seenTimes.get(posted) || 0) + 1;
          seenTimes.set(posted, nth);
          box.append(timeButton(posted + ' ' + nth, date));
        }
        list.append(box);
      }
      if (bottom) scrollListToBottom();
    }
  }

  newMsgBtn.onclick = () => {
    if (!canWriteRooms() || agent.disabled) return;
    if (roomMode === 'compose') {
      if (priorRoom?.id) {
        drafts.set(composeDraftKey(), '');
        const back = priorRoom;
        priorRoom = null;
        openRoom(back, {restore: true});
      } else {
        exitComposeToDirect();
      }
      return;
    }
    enterCompose(roomMode === 'room');
  };

  async function postToRoom(roomID, text) {
    if (send.disabled || agent.disabled || !canWriteRooms()) return;
    send.disabled = agent.disabled = true;
    notice.replaceChildren();
    try {
      const res = await fetch('/meet/api/rooms/' + encodeURIComponent(roomID) + '/post', {
        method: 'POST',
        cache: 'no-store',
        credentials: 'same-origin',
        redirect: 'error',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({text})
      });
      const body = await res.json().catch(() => ({}));
      if (!res.ok) {
        const retry = button('retry', 'Try again');
        retry.onclick = () => postToRoom(roomID, text);
        status(body.error || 'Could not send message.', retry);
        return;
      }
      if (input.value === text) input.value = '';
      drafts.write(input.value);
      drawMentionNote();
      if (body && (body.text || body.kind)) {
        body._fromPost = true;
        appendRoomEvent(body);
      }
      drawRoom();
      // @name calls only the named participant; an unknown @name is text and
      // the To line answers. Only a message that reached nobody says so.
      if (body && body.kind === 'human' && !body.to && !(body.also_to || []).length) status('Nobody was called.');
    } catch {
      const retry = button('retry', 'Try again');
      // No message id: the server cannot tell a repeat, so only the owner resends.
      retry.onclick = () => postToRoom(roomID, text);
      status('Could not reach Bashy. The message may already be sent.', retry);
    } finally {
      send.disabled = agent.disabled = false;
    }
  }

  async function createAndSendRoom(text) {
    if (send.disabled || agent.disabled || !canWriteRooms()) return;
    const chatTo = uniqueNames(composeTo.map(canonMemberName));
    const toSet = new Set(chatTo.map(n => n.toLowerCase()));
    const chatCc = uniqueNames(composeCc.map(canonMemberName)).filter(n => !toSet.has(n.toLowerCase()));
    if (!chatTo.length) {
      status('Choose at least one team member in To.');
      return;
    }
    send.disabled = agent.disabled = true;
    notice.replaceChildren();
    try {
      const res = await fetch('/meet/api/rooms', {
        method: 'POST',
        cache: 'no-store',
        credentials: 'same-origin',
        redirect: 'error',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({
          topic: roomTopic(chatTo),
          chat_to: chatTo,
          chat_cc: chatCc
        })
      });
      const st = await res.json().catch(() => ({}));
      if (!res.ok || !st?.id) {
        status(st.error || 'Could not create room.');
        return;
      }
      drafts.set(composeDraftKey(), '');
      const normalized = {
        ...st,
        chat_to: Array.isArray(st.chat_to) && st.chat_to.length ? st.chat_to : chatTo,
        chat_cc: Array.isArray(st.chat_cc) ? st.chat_cc : chatCc
      };
      openRooms = [normalized, ...openRooms.filter(r => r.id !== normalized.id)];
      priorRoom = null;
      roomRecipientsOpen = false;
      roomMode = 'room';
      activeRoom = normalized;
      roomEvents = [];
      rendered = '';
      try { sessionStorage.setItem(roomStorageKey(), normalized.id); } catch {}
      newMsgBtn.setAttribute('aria-expanded', 'false');
      connectRoomSocket(normalized.id);
      if (people.hidden) renderAgents();
      drawRoom();
      send.disabled = agent.disabled = false;
      await postToRoom(normalized.id, text);
    } catch {
      status('Could not create room.');
      send.disabled = agent.disabled = false;
    }
  }

  function remember(req) {
    pending = req;
    if (account) try {
      if (req) sessionStorage.setItem(storageKey(), JSON.stringify(req));
      else sessionStorage.removeItem(storageKey())
    } catch {}
  }

  function restore() {
    pending = null;
    if (account) try {
      pending = JSON.parse(sessionStorage.getItem(storageKey()))
    } catch {}
  }
  if (account) {
    try {
      machine = localStorage.getItem(preference) || ''
    } catch {}
    restore()
    askNow();
  }

  if (account && window.todayBoards) {
    more = button('more', '•••');
    more.setAttribute('aria-label', 'Views');
    menu = el('nav', {id:'today-chat-menu', class:'tc-pop', 'aria-label':'Views'});
    more.setAttribute('aria-controls', menu.id);
    head.append(more);
    people.after(menu);
    closeMenus();
    more.onclick = () => {
      const open = menu.hidden;
      closeMenus();
      menu.hidden = !open;
      more.setAttribute('aria-expanded', String(open));
    };
    boards = window.todayBoards({
      menu, account, machine: () => machine, closeMenu: closeMenus,
      rooms: document.querySelector('meta[name="today-rooms-updated"]')?.content,
      draft(text) {
        const assistant = agents.find(a => a.seat === 'assistant');
        closeViewer();
        if (!assistant || assistant.busy || assistant.stopped || agent.disabled || pending || view.needs_assistant) {
          status('Choose an available assistant before preparing an assignment.');
          return false;
        }
        choose(assistant);
        if (input.value.trim() || !replying.hidden) {
          status('Finish your existing draft before preparing an assignment.');
          return false;
        }
        input.value = text;
        drafts.write(text);
        input.focus();
        return true;
      }
    });
  }

  function computers(res) {
    let choices;
    try {
      choices = JSON.parse(res.headers.get('X-Today-Computers'))
    } catch {}
    if (!choices?.length) return;
    if (!machine) {
      const early = key(), sending = pending;
      if (sending) remember(null);
      machine = res.headers.get('X-Today-Machine') || '';
      boards?.selected();
      drafts.move(early);
      try {
        localStorage.setItem(preference, machine)
      } catch {}
      if (sending) remember(sending);
      else restore();
      askNow();
    }
    computer.replaceChildren(...choices.map(c => new Option(c.name, c.id)));
    computer.value = machine;
    computerLabel.hidden = choices.length === 1 && !!computer.value;
  }
  computer.onchange = () => {
    if (!computer.value || machine === computer.value || send.disabled) return;
    drafts.set(key(), input.value);
    boards?.changed();
    machine = computer.value;
    try {
      localStorage.setItem(preference, machine)
    } catch {}
    active = '';
    seen.clear();
    agents = [];
    view = {};
    input.value = '';
    rendered = '';
    people.replaceChildren();
    notice.replaceChildren();
    agent.textContent = 'Assistant';
    showBadge(null);
    list.replaceChildren();
    closeMenus();
    restore();
    clearAway();
    awaySaid = '';
    askNow();
    load();
  };

  const READ_TIMEOUT_MS = 5000;
  const SEND_TIMEOUT_MS = 6000;
  let loadAbort = null, teamKnown = false;
  function chatSignal(ms, parent) {
    if (!parent && typeof AbortSignal !== 'undefined' && AbortSignal.timeout) return AbortSignal.timeout(ms);
    const ctl = new AbortController();
    const t = setTimeout(() => ctl.abort(), ms);
    if (parent) {
      if (parent.aborted) { clearTimeout(t); ctl.abort(); }
      else parent.addEventListener('abort', () => { clearTimeout(t); ctl.abort(); }, {once: true});
    }
    ctl.signal.addEventListener('abort', () => clearTimeout(t), {once: true});
    return ctl.signal;
  }

  function request(body, signal) {
    const post = account || body.op === 'send';
    const ms = body.op === 'send' ? SEND_TIMEOUT_MS : READ_TIMEOUT_MS;
    const headers = {
      'Content-Type': 'application/json'
    };
    if (account) Object.assign(headers, {
      'X-Today-Account': account,
      'X-Today-Machine': machine,
      'X-Today-Operation': body.op
    });
    if (!account) delete body.op;
    return fetch('/api/today/chat/messages', {
      method: post ? 'POST' : 'GET',
      cache: 'no-store',
      credentials: 'same-origin',
      redirect: 'error',
      headers,
      signal: chatSignal(ms, signal),
      body: post ? JSON.stringify(body) : undefined
    });
  }
  let ended;
  const current = () => agents.find(a => a.id === active) || (ended?.id === active ? ended : null);

  function label(a, details) {
    const meta = [a.tool, a.model, a.level].filter(Boolean);
    const badge = a.badge && window.bashyBoard?.agentBadge;
    const line = el('span', {
      class: 'tc-label'
    }, el('strong', {}, a.nick), el('span', {}, badge ? (a.badge.about ? ' · ' + a.badge.about : '') : a.label?.startsWith(a.nick) ? a.label.slice(a.nick
      .length) : meta.length ? ' · ' + meta.join(' · ') : ''));

    const last = historyFor(a).at(-1);
    const waiting = last && last.role !== 'owner' && /\?\s*$/.test(last.text);
    const state = a.stopped || (a.busy ? 'busy' : !a.running ? 'not running' : working(a) ? 'working' : waiting ?
      'Waiting for you' : 'ready');
    line.append(el('small', {
      class: 'tc-state' + (a.stopped ? ' tc-stopped' : '')
    }, state));
    if (details) line.querySelector('strong').after(line.querySelector('.tc-state'));
    if (details && badge) line.append(badge(a.badge, {still:true}));
    else if (details && a.seats.includes('assistant')) line.append(el('small', {}, 'your assistant'));
    if (a.notice) line.append(el('small', {}, a.notice));
    if (a.context) line.append(el('small', {class:'tc-context', title:a.context}, a.context));
    else if (details && a.work) line.append(el('small', {}, 'runs: ' + a.work));
    return [el('span', {
      class: 'tc-dot' + (a.running ? ' live' : ''),
      title: state,
      'aria-label': state
    }), line];
  }

  // The badge of the open chat stands beside the button that names the agent.
  // It is drawn again only when it changes, so an open card stays open.
  let badgeShown = '';
  function showBadge(b) {
    const draw = window.bashyBoard?.agentBadge, now = b && draw ? JSON.stringify(b) : '';
    if (now === badgeShown) return;
    badgeShown = now;
    to.querySelector('.agent-badge')?.remove();
    if (now) agent.after(draw(b));
  }

  function historyFor(a) {
    return (view.messages || []).filter(m => m.agent_key && a.agent_key ?
      m.agent_key === a.agent_key || m.agent_key === a.session_key : a.seats.includes(m.seat || 'assistant'));
  }

  // What a minute without a reply means. The delivery receipt is not a reply,
  // so its age counts on each poll, also when the transcript did not change.
  function awaited(a, messages = historyFor(a)) {
    const sent = messages.findLast(m => m.role === 'owner');
    // A session that ended or stopped has its own line.
    const minutes = a.running && !a.stopped && sent?.seat && sent.seat !== 'assistant' &&
      ['waiting', 'delivered', 'sent'].includes(sent.status) ?
      Math.floor((Date.now() - Date.parse(sent.ts)) / 60000) : 0;
    // While its terminal moves, the agent works and the answer is to come.
    return {sent, minutes, late: minutes >= 1 && !!a.active, overdue: minutes >= 1 && !a.active};
  }

  function working(a) {
    if (!a.running || a.busy || awaited(a).overdue) return false;
    const m = historyFor(a).at(-1);
    return a.seats.includes('assistant') && view.working || m?.role === 'owner' && ['sent', 'delivered',
      'waiting'
    ].includes(m.status);
  }

  function roster() {
    const map = new Map();
    const assigned = new Set();
    const seats = view.phone ? view.seats || [] : view.seats?.length ? view.seats : [{
      id: 'assistant',
      name: view.assistant_name
    }];
    for (const seat of seats) {
      if (!seat.name && seat.id !== 'assistant') continue;
      const member = members.find(m => seat.agent_key ?
        m.window === seat.session_key && !!m.window || !m.one_shot && (m.agent_key === seat.agent_key || seat.role_key && m.agent_key === seat.role_key) :
        m.name === seat.name || m.nick === seat.name);
      if (view.needs_assistant && !account && seat.id === 'assistant') continue;
      if (member) assigned.add(member);
      const id = seat.agent_key || member?.agent_key || member?.name || seat.name || 'assistant';
      const a = map.get(id) || {
        ...member,
        ...seat,
        id,
        memberName: member?.name,
        nick: member?.nick || seat.nick || seat.name || 'Assistant',
        running: false,
        seat: seat.id,
        seats: []
      };
      // Keep a single destination. A title alone is no evidence of a session.
      const live = seat.live ?? (seat.id === 'assistant');
      if (!a.running && (live || seat.stopped)) {
        a.seat = seat.id;
        a.context = seat.context;
        a.session_key = seat.session_key;
        a.active = seat.active;
        a.terminal = seat.terminal;
        a.stopped = seat.stopped;
        a.notice = seat.notice;
        a.nick = member?.nick || seat.nick || a.nick;
        a.label = seat.label || a.label;
      } else if (!a.session_key && seat.session_key) {
        // Keep the screen of the session this agent already has.
        a.context = seat.context;
        a.session_key = seat.session_key;
        a.active = seat.active;
        a.terminal = seat.terminal;
      }
      a.running ||= live;
      a.seats.push(seat.id);
      if (seat.id.startsWith('manager:')) a.work = seat.task;
      map.set(id, a);
    }
    for (const task of background || []) {
      const member = members.find(m => m.name === task.name);
      if (!member || map.has(task.window)) continue;
      if (member.window === task.window) assigned.add(member);
      map.set(task.window, {
        id: task.window, window: task.window, terminal: task.terminal,
        nick: member.nick || member.name, name: member.name, memberName: member.name,
        seats: [], one_shot: true, busy: true, running: false,
        reports_to: task.reports_to, starter: task.starter
      });
    }
    for (const m of members) {
      const id = m.one_shot && m.window || m.agent_key || m.name;
      if (!assigned.has(m) && !map.has(id)) map.set(id, {
        ...m,
        id,
        memberName: m.name,
        nick: m.nick || m.name,
        seats: [],
        busy: !!m.working,
        running: false
      });
    }
    // A member's session that ended is no address. The next message starts one.
    for (const a of map.values())
      if (!a.running && !a.stopped && a.memberName && a.seat?.startsWith('member:')) a.seat = undefined;
    const rank = a => a.stopped ? 2 : a.seats.includes('assistant') ? 0 : a.running || a.busy ? 1 : 3;
    // Keep the chosen conversation visible even after the server drops
    // its seat from the list of live recipients.
    const previous = current();
    if (previous?.session_key && !map.has(active)) {
      const same = Array.from(map.values()).find(a => a.session_key === previous.session_key);
      if (same) active = same.id;
    }
    ended = previous && (view.phone || previous.seat?.startsWith('session:')) && !map.has(active) ?
      {...previous, running:false, stopped:''} : null;
    agents = Array.from(map.values()).sort((a, b) => rank(a) - rank(b));
    for (const a of agents) {
      const count = replies(a);
      // A chat the server knows starts counting from here if it leaves the list.
      if (!seen.has(a.id) || a.id === active || onServer(a)) seen.set(a.id, count);
    }
    // Keep the open list fixed under the pointer. Chat can still refresh.
    if (people.hidden) renderAgents();
    else refreshPeople = true;
    if (agents.length) {
      const key = 'today.wait.' + location.pathname;
      let session;
      try { session = sessionStorage.getItem(key); sessionStorage.removeItem(key); } catch {}
      if (session) openWaitingTerminal(session);
    }
    if (wanted && !active) {
      openWanted();
      if (active) return;
    }
    if (roomMode === 'room' || isFreshCompose()) {
      drawRoom();
      return;
    }
    if (view.phone && !current()) {
      if (agents.length) return choose(drafts.agent() || agents[0], false);
      active = null;
      form.hidden = true;
      agent.textContent = 'No running agents';
      showBadge(null);
      list.replaceChildren(el('div', {class:'tc-empty'}, 'Start an agent on your computer to chat here.'));
      return;
    }
    if (!active && view.needs_assistant && !account) {
      agent.textContent = 'Choose an agent';
      showBadge(null);
      form.hidden = true;
      assistantAction();
      list.replaceChildren(el('div', {class:'tc-empty'}, 'Choose an agent to talk to.'));
      if (!agents.length) unavailable('No team members are available.');
      else if (!people.dataset.opened) {
        people.dataset.opened = 'yes';
        agent.click()
      }
    } else if (!active) choose(agents.find(a => a.seats.includes(pending?.seat)) || drafts.agent() || agents[0], false);
    else if (current()) {
      if (current().busy || current().stopped || !canWriteDirect()) {
        launch.hidden = true;
        send.disabled = true;
        start = null;
      } else if (current().seat && fresh !== active) {
        launch.hidden = true;
        send.disabled = false;
      } else if (launch.hidden && (form.hidden || send.textContent === 'Send')) {
        prepareStart(current()).catch(() => unavailable('Could not load sprints.'));
      }
      draw();
    } else {
      closeViewer();
      terminal.hidden = true;
      send.disabled = true;
      assistantAction();
      unavailable('This agent is no longer available.');
    }
  }
  async function assistantSignIn(enter) {
    enter.disabled = true;
    try {
      const res = await fetch('/api/today/chat/assistant/signin', {
        method: 'POST'
      });
      const body = await res.json();
      status(body.message || body.error || 'Could not open the sign-in page.');
    } catch {
      status('Could not open the sign-in page. Try again.');
    } finally {
      enter.disabled = false;
    }
  }
  function choose(a, focus = true) {
    if (!a || agent.disabled) return;
    const leavingRoom = roomMode === 'room' || isFreshCompose();
    const wasCompose = roomMode === 'compose';
    priorRoom = null;
    roomRecipientsOpen = false;
    if (leavingRoom) {
      if (wasCompose) drafts.set(composeDraftKey(), '');
      else saveCurrentDraft();
      closeRoomSocket();
      roomMode = '';
      activeRoom = null;
      roomEvents = [];
      composeTo = [];
      composeCc = [];
      recipients.hidden = true;
      recipientsSig = '';
      newMsgBtn.setAttribute('aria-expanded', 'false');
      try { sessionStorage.removeItem(roomStorageKey()); } catch {}
    } else if (active) {
      drafts.set(key(), input.value);
    }
    ended = null;
    if (a.id !== active) {
      replying.onclick();
      fresh = '';
      closeViewer();
    }
    const early = !active && key();
    active = a.id;
    if (early && drafts.get(early)) {
      drafts.move(early);
      input.value = drafts.get(key());
    }
    seen.set(a.id, replies(a));
    for (const row of people.querySelectorAll('[data-agent]'))
      if (row.dataset.agent === active) row.classList.remove('tc-new'), row.querySelector('.tc-unread')?.remove();
    for (const row of people.querySelectorAll('button')) row.setAttribute('aria-current', String(row.dataset.agent ===
      active));
    rendered = '';
    closeMenus();
    launch.hidden = true;
    notice.replaceChildren();
    if (leavingRoom || focus || !input.value) input.value = drafts.get(key()) ?? (a.seats.includes(pending?.seat) ? pending
      .text : '');
    send.disabled = false;
    if (a.busy || a.stopped || !canWriteDirect()) {
      send.disabled = true;
      start = null
    } else if (!a.seat) prepareStart(a).catch(() => {
      if (active === a.id) unavailable('Could not load sprints.')
    });
    draw();
    drawBack();
    if (!ended && !a.stopped && failures.has(key())) showFailed();
    if (focus) (a.busy || a.stopped || !canWriteDirect() ? agent : input).focus({
      preventScroll: true
    });
  }

  let terminalView, watchingKey, watchingAgent;
  function marked() {
    const on = !!terminalView || !idle.hidden || !off.hidden;
    card.classList.toggle('tc-watching', on);
    terminal.setAttribute('aria-pressed', String(on));
    chat.setAttribute('aria-pressed', String(!on));
  }
  function closeViewer() {
    terminalView?.close();
    terminalView = watchingKey = watchingAgent = null;
    viewer.hidden = idle.hidden = off.hidden = true;
    marked();
  }
  marked();
  // A background window is a viewer address only, never a chat destination.
  const screenKey = a => a.one_shot ? a.window : a.running && a.session_key;
  function terminalButton(a) {
    if (terminalOff) {
      // The tab stays for an agent with a running session; choosing it
      // shows the sentence and sends no request.
      terminal.hidden = !a.running;
      terminal.disabled = false;
      terminal.title = '';
      if (terminal.hidden && !off.hidden) closeViewer();
      marked();
      return;
    }
    phoneHint.hidden = !(view.phone && view.terminal_needs_permission && a?.running);
    const local = !account && view.can_terminal && window.watchAgentTerminal;
    // A member can remain on the team after its launch disappears. Keep
    // that last screen until an explicit switch or another launch.
    const same = screenKey(a) ? screenKey(a) === watchingKey : a.id === watchingAgent && !a.running;
    if (terminalView && (!local || !same)) closeViewer();
    terminal.hidden = !local && !terminalView;
    if (terminal.hidden && !idle.hidden) closeViewer();
    const screen = screenKey(a) && a.terminal;
    terminal.disabled = !terminalView && !!screen && !a.terminal.watch;
    terminal.title = screen ? a.terminal.reason || (terminal.disabled ? 'Unavailable. No capture available.' : '') : '';
    if (idle.hidden) return;
    if (screen && !terminal.disabled) return watch(a);
    showIdle(a);
  }
  function showIdle(a) {
    idleText.textContent = a.stopped ? 'This session cannot be watched while it is stopped.' :
      a.nick + (a.one_shot || a.busy ? ' is working in the background. That work has no terminal to show.' :
      ' has no running session, so there is no terminal to show.');
    idleText.textContent = 'Unavailable. ' + idleText.textContent;
    startSession.hidden = !(view.can_start && a.memberName && !a.busy && !a.stopped && !a.session_key);
    idle.hidden = false;
    marked();
  }
  function watch(a) {
    idle.hidden = true;
    watchingKey = screenKey(a);
    watchingAgent = a.id;
    viewer.hidden = false;
    terminalView = window.watchAgentTerminal(viewer, watchingKey);
    marked();
  }
  startSession.onclick = () => {
    const a = current();
    if (!a) return;
    closeViewer();
    // An assistant answers without a session. This start gives it one.
    if (a.seat) {
      fresh = a.id;
      launch.hidden = true;
      prepareStart(a).catch(() => {
        if (active === a.id) unavailable('Could not load sprints.')
      });
    }
    draw();
    input.focus();
  };
  chat.onclick = () => {
    if (!terminalView && idle.hidden && off.hidden) return;
    closeViewer();
    if (current()) terminalButton(current());
  };
  terminal.onclick = () => {
    const a = current();
    if (!a || terminal.hidden || terminal.disabled) return;
    if (terminalOff) {
      if (!off.hidden) return;
      closeMenus();
      off.hidden = false;
      marked();
      return;
    }
    if (terminalView || !idle.hidden) return;
    closeMenus();
    if (screenKey(a) && a.terminal?.watch) watch(a);
    else showIdle(a);
  };
  window.addEventListener('pagehide', closeViewer);

  // Who to ask about background work: the one it reports to, or the assistant,
  // and only one that takes messages now.
  function bossOf(a) {
    const up = a.reports_to || '', name = up.startsWith('member:') ? up.slice(7) : chain.find(r => r.role === up)?.member;
    const can = agents.filter(o => o !== a && o.running && !o.stopped);
    return can.find(o => o.seats.includes(up.replace('conductor:', 'manager:')) || name && [o.name, o.memberName].includes(name)) ||
      can.find(o => o.seats.includes('assistant'));
  }

  // When a message was posted, in the reader's locale and time zone. Only a
  // full timestamp with its zone counts; Go's zero time (year 1) is no time.
  const stamped = /^\d{4}-\d\d-\d\dT\d\d:\d\d(:\d\d(\.\d+)?)?(Z|[+-]\d\d:?\d\d)$/;
  function postedAt(m) {
    const ms = stamped.test(m.ts) ? Date.parse(m.ts) : NaN;
    return ms > 0 ? new Date(ms) : null;
  }
  const clock = new Intl.DateTimeFormat(undefined, {hour:'numeric', minute:'2-digit'});
  const calendar = new Intl.DateTimeFormat(undefined, {year:'numeric', month:'long', day:'numeric'});
  const fullTime = new Intl.DateTimeFormat(undefined, {weekday:'long', year:'numeric', month:'long', day:'numeric',
    hour:'numeric', minute:'2-digit'});
  function dayName(date) {
    const back = new Date(), day = date.toDateString();
    if (day === back.toDateString()) return 'Today';
    back.setDate(back.getDate() - 1);
    return day === back.toDateString() ? 'Yesterday' : calendar.format(date);
  }
  // The full time is drawn by CSS from data-full, so it is never part of the
  // message's text. openTime keeps a tapped one open when the list is redrawn.
  let openTime = '';
  function timeButton(id, date) {
    const full = fullTime.format(date);
    const b = el('button', {type:'button', class:'tc-time', 'data-time':id, 'data-full':full, 'aria-label':'Posted ' + full},
      el('time', {datetime:date.toISOString()}, clock.format(date)));
    if (id === openTime) b.dataset.open = '';
    b.onclick = () => {
      openTime = openTime === id ? '' : id;
      for (const other of list.querySelectorAll('.tc-time'))
        other.toggleAttribute('data-open', other.dataset.time === openTime);
    };
    return b;
  }
  document.addEventListener('click', e => {
    if (e.target.closest?.('.tc-time')) return;
    openTime = '';
    for (const b of list.querySelectorAll('.tc-time[data-open]')) b.removeAttribute('data-open');
  });

  function draw() {
    if (roomMode === 'room' || isFreshCompose()) return drawRoom();
    drawMentionNote();
    roomTitleSig = '';
    const a = current();
    if (!a) return;
    if (roomMode !== lastHistoryMode) {
      if (roomMode === 'compose') olderHistoryKey = '';
      lastHistoryMode = roomMode;
    }
    if (olderHistoryKey && olderHistoryKey !== key()) olderHistoryKey = '';
    newMsgBtn.hidden = !(canWriteRooms() && teamMembers().length >= 2);
    newMsgBtn.setAttribute('aria-expanded', String(roomMode === 'compose'));
    teamHint.hidden = !(view.phone && canWriteRooms() && teamDenied);
    renderRecipientsBar();
    terminalButton(a);
    const directReadOnly = !canWriteDirect();
    form.hidden = directReadOnly || !!a.one_shot || !!a.busy || !!ended || !!a.stopped;
    if (directReadOnly || ended || a.stopped) {
      send.disabled = true;
      if (ended || a.stopped) notice.replaceChildren();
    } else if (roomMode === 'compose' && !composeTo.length) {
      send.disabled = true;
    } else if (roomMode === 'compose' && composeTo.length === 1 && !a.busy && !a.stopped && !ended) {
      send.disabled = false;
    }
    assistantAction();
    const task = (a.task || '').trim().replace(/[.]+$/, '');
    const boss = a.one_shot && bossOf(a);
    availability.textContent = a.one_shot ? a.nick + ' is working in the background and takes no messages until this work ends.' +
      (boss ? ' Contact ' + boss.nick + ' instead.' : '') : ended ? a.nick + "'s session has ended." : a.stopped ?
      'This session cannot take messages while stopped.' : a.busy ? a.nick + ' is busy with other work' + (task ? ': ' + task : '') +
      '.' :
      a.seat && !a.running && a.seat !== 'assistant' ? a.nick +
      "'s session has ended. Your message waits for the next one." : '';
    if (terminal.disabled && !terminal.hidden) availability.append(' ', terminal.title);
    if (boss) {
      const contact = button('starter','Chat with ' + boss.nick);
      contact.onclick = () => choose(boss);
      availability.append(' ', contact);
    }
    availability.hidden = !availability.textContent;
    agent.replaceChildren(...label(a, false));
    showBadge(a.badge);
    agent.querySelector('strong').id = 'today-chat-title';
    send.textContent = a.seat && fresh !== a.id ? 'Send' : 'Start and send';
    input.placeholder = 'Message ' + a.nick;
    const allMessages = historyFor(a);
    const cutoff = Date.now() - DAY_MS;
    let olderCount = 0;
    const recentMessages = allMessages.filter(m => {
      const d = postedAt(m);
      if (d && d.getTime() < cutoff) {
        olderCount++;
        return false;
      }
      return true;
    });
    const showingOlder = olderHistoryKey === key();
    const messages = showingOlder ? allMessages : recentMessages;
    renderHistoryBar(olderCount, showingOlder);
    const {sent, minutes, late, overdue} = awaited(a, allMessages);
    const canWatch = overdue && !terminal.hidden && !terminal.disabled && !!a.session_key;
    const recent = preview && preview.key === (a.session_key || a.window) ? preview.lines : '';
    // The day is part of it: "Today" turns into "Yesterday" at midnight.
    const hash = JSON.stringify([new Date().toDateString(), view.assistant_turn, a.session_key, recent, showingOlder, olderCount, messages, working(a), !!ended, a.stopped, directReadOnly, overdue, late && minutes, canWatch]);
    if (rendered === hash) return;
    const bottom = !rendered || list.scrollHeight - list.clientHeight - list.scrollTop < 80;
    rendered = hash;
    const focused = list.contains(document.activeElement) && document.activeElement.dataset.time;
    list.replaceChildren();
    let last = '', lastDay = '';
    const seen = new Map();
    for (const m of messages) {
      const own = m.role === 'owner';
      if (own) last = m.text;
      const box = el('div', {
        class: 'tc-msg' + (own ? ' tc-owner' : '')
      });
      (own ? appendSafeText : appendAnswer)(box, m.text || '');
      if (m.recipient) box.append(el('div', {class:'tc-who'}, 'To ' + m.recipient));
      if (m.update_id && !directReadOnly && !ended && !a.stopped && a.seats.includes(m.seat)) {
        const reply = el('button', {type:'button', class:'tc-msg-retry'}, 'Reply to ' + (m.speaker || a.nick));
        reply.onclick = () => {
          replying.dataset.update = m.update_id;
          replying.textContent = 'Reply to ' + (m.speaker || a.nick) + ' ×';
          replying.hidden = false;
          input.focus();
        };
        box.append(reply);
      }
      if (m.status === 'error' && last && !directReadOnly && !ended && !a.stopped) {
        const text = last,
          retry = el('button', {
            type: 'button',
            class: 'tc-msg-retry'
          }, 'Try again');
        retry.onclick = () => deliver(text, a.seat);
        box.append(retry);
      }
      if (m.signed_out && m === messages.at(-1) && !account && !view.phone) {
        const enter = el('button', {
          type: 'button',
          class: 'tc-msg-retry tc-signin'
        }, 'Sign in');
        enter.onclick = () => assistantSignIn(enter);
        box.append(enter);
      }
      if (m.status === 'error') box.append(el('div', {
        class: 'tc-who'
      }, 'Failed'));
      else if (!((overdue || late) && m === sent) && (m.delivery || ['pending', 'queued', 'failed'].includes(m.status))) box.append(el('div', {
        class: 'tc-who'
      }, m.delivery || m.status));
      const date = postedAt(m);
      if (date) {
        if (date.toDateString() !== lastDay) list.append(el('div', {class:'tc-day'}, dayName(date)));
        lastDay = date.toDateString();
        // Two messages can carry the same time: the count tells them apart.
        const posted = m.role + ' ' + m.ts, nth = (seen.get(posted) || 0) + 1;
        seen.set(posted, nth);
        box.append(timeButton(posted + ' ' + nth, date));
      }
      list.append(box);
    }
    if (recent) list.append(el('pre', {class:'tc-empty', style:'white-space:pre-wrap;overflow-wrap:anywhere'}, recent));
    else if (a.one_shot) list.append(el('div', {class:'tc-empty'}, 'No recent output available.'));
    else if (overdue) {
      const wait = el('div', {class:'tc-empty', role:'status'},
        'No reply yet. The agent may still be working or may have answered only in the terminal.');
      if (canWatch) {
        const watch = button('view-terminal', 'View terminal');
        watch.className = 'tc-switch';
        watch.onclick = () => terminal.click();
        wait.append(' ', watch);
      }
      list.append(wait);
    } else if (late) list.append(el('div', {class:'tc-empty', role:'status'},
      a.nick + ' is still working (' + minutes + ' min). The answer comes here.'));
    else if (working(a)) list.append(el('div', {
      class: 'tc-empty'
    }, a.nick + ' is working…'));
    else if (!messages.length && !directReadOnly && !ended && !a.stopped) list.append(el('div', {
      class: 'tc-empty'
    }, olderCount > 0 ? 'No messages in the last 24 hours.' : 'Write to ' + a.nick + ' below.'));
    if (!account && !view.phone && !ended && !a.stopped && a.seat === 'assistant' && a.session_key && view.assistant_turn) {
      const stop = button('stop', 'Stop');
      const body = JSON.stringify({id: view.assistant_turn, window: a.session_key});
      stop.onclick = async () => {
        stop.disabled = true;
        try {
          const response = await fetch('/api/today/chat/stop', {
            method: 'POST', headers: {'Content-Type': 'application/json'}, body
          });
          if (!response.ok) throw new Error();
          await load();
        } catch {
          stop.disabled = false;
          status('Could not stop this answer. Check the current session.');
        }
      };
      list.append(stop);
    }
    if (!ended && !a.stopped && failures.has(key())) showFailed();
    if (bottom) scrollListToBottom();
    if (focused) Array.from(list.querySelectorAll('.tc-time')).find(b => b.dataset.time === focused)?.focus({preventScroll: true});
  }

  function status(text, action) {
    notice.replaceChildren(el('span', {
      id: 'today-chat-state'
    }, text));
    if (action) notice.append(' ', action);
  }

  function failure(body, again) {
    if (body.sign_in_required) {
      closeViewer();
      closeMenus();
      card.classList.add('tc-locked');
      notice.replaceChildren(el('a', {
        id: 'today-chat-signin',
        href: 'login?next=%2Ftoday%2F'
      }, 'Sign in to chat with your assistant'));
      return;
    }
    const retry = button('retry', 'Try again');
    retry.onclick = again;
    status(body.error || 'Could not connect.', retry);
  }
  const schedule = (working, retry) => {
    clearTimeout(timer);
    // Retry quickly after a failed read; the usual cadence is unchanged. On a
    // paired phone the existing poll is at most 4s so removal clears within
    // 5s while visible (A-268).
    timer = setTimeout(() => document.hidden || slot.hidden ? schedule(false) : load(),
      retry ? 2000 : working ? (account ? 4000 : 1500) : (view.phone || agents.some(a => a.running) ? 4000 : 15000))
  };
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden && !slot.hidden && !send.disabled) load();
  });
  async function load() {
    if (loadAbort) loadAbort.abort();
    const ctl = loadAbort = new AbortController();
    const n = ++epoch;
    try {
      const res = await request({
          op: 'read'
        }, ctl.signal);
      // A good answer whose body fails or stops halfway is a failed read,
      // never an empty chat: the last good view stays.
      const data = res.ok ? await res.json() : await res.json().catch(() => ({}));
      if (n !== epoch) return;
      if (account) computers(res);
      if (!res.ok) {
        if (!account && (res.status === 401 || res.status === 403)) dropConversations();
        failure(data, load);
        schedule(false);
        return
      }
      if (notice.querySelector('#today-chat-retry,#today-chat-signin') && !pending) notice
        .replaceChildren();
      card.classList.remove('tc-locked');
      view = data;
      noteReplies(data.messages);
      const wantTeam = !account && !!(data.can_start || data.chat_write), wantRooms = canUseLocalRooms();
      if (!wantTeam) {
        teamDenied = false;
        members = background = chain = [];
      }
      if (!wantRooms) openRooms = [];
      // Draw the saved conversation now; team and rooms follow side by side,
      // so slow side reads never hold back the answer. Choosing a person
      // ("wanted") waits for the team answer or its failure, as does the
      // first draw, which needs a team list (at most one time limit).
      // A conversation chosen in Messages or a saved room is drawn once found.
      const restoring = wantRooms && !wanted && ((savedRoomID && !roomMode) || !!wantedConversation);
      if (!restoring && !wanted && (!wantTeam || teamKnown)) {
        roster();
        openDiscuss();
      }
      // A side read that fails, ends by time or stops halfway keeps the last
      // good list; only a true 401/403 clears it.
      const side = (url, opts) => fetch(url, {cache: 'no-store', credentials: 'same-origin', ...opts,
          signal: chatSignal(READ_TIMEOUT_MS, ctl.signal)})
        .then(r => r.ok ? r.json().then(body => ({body}), () => null) : {denied: r.status === 401 || r.status === 403})
        .catch(() => null);
      const [team, rooms, titles] = await Promise.all([wantTeam ? side('/api/team') : null,
        wantRooms ? side('/meet/api/rooms') : null, wantRooms ? ownerRoomTitles(ctl.signal) : null]);
      if (n !== epoch) return;
      if (wantTeam && (team?.denied || team?.body)) teamKnown = true;
      if (wantTeam && team?.denied) {
        teamDenied = !!data.phone;
        members = background = chain = [];
      } else if (wantTeam && team?.body) {
        teamDenied = false;
        // Assignment and starting a session are separate owner actions.
        ({members = [], chain = [], background = []} = team.body || {});
        members ||= [];
        chain ||= [];
        background ||= [];
      }
      if (wantRooms && rooms?.denied) openRooms = [];
      else if (wantRooms && Array.isArray(rooms?.body))
        openRooms = rooms.body.filter(r => r && r.id && !roomEnded(r) && Array.isArray(r.chat_to) && r.chat_to.length > 0)
          .map(r => titledRoom(r, titles));
      if (wantRooms) {
        if (wantedConversation && !wanted) {
          const id = wantedConversation;
          wantedConversation = savedRoomID = '';
          roster();
          if (await openConversation(id, ctl.signal)) {
            if (n !== epoch) return;
            schedule(data.working || agents.some(working));
            return;
          }
          if (n !== epoch) return;
        }
        if (savedRoomID && !wanted && !roomMode) {
          const targetID = savedRoomID;
          savedRoomID = '';
          let found = openRooms.find(r => r.id === targetID);
          if (!found) {
            const oneRes = await fetch('/meet/api/rooms/' + encodeURIComponent(targetID), {cache: 'no-store', credentials: 'same-origin', signal: chatSignal(READ_TIMEOUT_MS, ctl.signal)}).catch(() => null);
            if (oneRes?.ok) {
              const oneData = await oneRes.json().catch(() => null);
              found = oneData?.state || (oneData?.id ? oneData : null);
              if (found?.id === targetID) found = titledRoom(found, await ownerRoomTitles(ctl.signal));
            } else if (oneRes?.status === 404) {
              try { sessionStorage.removeItem(roomStorageKey()); } catch {}
            }
          }
          if (n !== epoch) return;
          if (found?.id && !roomEnded(found)) {
            openRoom(found, {restore: true});
            roster();
            schedule(data.working || agents.some(working));
            return;
          }
        }
      }
      roster();
      openDiscuss();
      // The chat the settled page shows counts as opened (not one passed on
      // the way to a wanted conversation).
      readShown();
      if (data.needs_assistant && account && current()?.seat === 'assistant') status(
        'Choose an assistant on your computer.');
      else if (!roomMode && pending?.auto && !send.disabled && current()?.seats.includes(pending.seat))
        return deliver(pending.text, pending.seat, pending.id, pending.draft ?? pending.text);
      schedule(data.working || agents.some(working));
    } catch {
      if (n === epoch) {
        failure({error: 'Could not reach Bashy.'}, load);
        schedule(false, true)
      }
    }
  }

  function unavailable(text) {
    launch.hidden = true;
    if (account && !(slot.dataset.views || '').split(' ').includes('team')) return status(text);
    status(text, el('a', {
      href: account ? '/view/team' : '/team/'
    }, 'Team'))
  }
  function choiceRow(...children) {
    return el('button', {type:'button', class:'tc-agent'}, ...children);
  }

  function renderAgents() {
    people.replaceChildren();
    for (const a of agents) {
      const row = choiceRow(...label(a, true));
      row.dataset.agent = a.id;
      if (directUnread(a)) {
        row.classList.add('tc-new');
        row.append(el('strong', {class:'tc-unread'}, 'Unread'));
      }
      row.setAttribute('aria-current', String(!roomMode && a.id === active));
      row.onclick = () => {
        const latest = agents.find(item => item.id === a.id);
        if (!latest || latest.session_key !== a.session_key) {
          closeMenus();
          agent.focus();
          return status('This session has changed. Choose an agent again.');
        }
        setBack(null);
        markConversationRead(directID(latest));
        choose(latest);
      };
      people.append(row);
    }
    const running = agents.filter(a => a.running && (a.session_key || a.seat?.startsWith('session:'))).length;
    if (agents.length) people.append(el('small', {class:'tc-count'},
      running + (running === 1 ? ' running session. ' : ' running sessions. ') +
      'The feed also counts stopped agents and agents without a chat terminal.'));
    assistantAction();
    if (canUseLocalRooms() && openRooms.length) {
      people.append(el('small', {class: 'tc-room-heading'}, 'Conversations'));
      for (const r of openRooms) {
        const summary = (r.title && shortTitle(r.title)) || recipientSummary(r.chat_to, r.chat_cc) || r.topic || 'Conversation';
        const row = el('button', {type: 'button', class: 'tc-room-row', 'data-room': r.id},
          el('span', {class: 'tc-dot live', title: 'open', 'aria-label': 'open'}),
          el('span', {class: 'tc-label'}, el('span', {class: 'tc-room-title'}, summary)));
        row.setAttribute('aria-current', String(roomMode === 'room' && activeRoom?.id === r.id));
        if (unreadOnServer.has('group:' + r.id)) {
          row.classList.add('tc-new');
          row.append(el('strong', {class: 'tc-unread'}, 'Unread'));
        }
        row.onclick = () => openRoom(r, {focus: true});
        people.append(row);
      }
    }
  }

  function workPicker(a, projects) {
    const folders = projects.filter(p => !p.number);
    const cards = projects.filter(p => p.number);
    // A chat needs no sprint. Without one the computer picks the folder,
    // unless it offers several and the owner chooses.
    const fresh = {id: 'new', name: 'No sprint'};
    const choices = [fresh, ...cards];
    const title = p => p.number ? p.number + ' · ' + p.name : p.name;
    const key = 'today.sprint.' + a.id;
    const toggle = button('sprint', fresh.name);
    toggle.setAttribute('aria-controls', people.id);
    toggle.setAttribute('aria-expanded', 'false');
    const project = el('select', {id:'today-chat-project', 'aria-label':'Folder'},
      ...folders.map(p => new Option(p.name, p.id)));
    const folder = el('label', {}, 'Folder ', project);
    let selected = fresh, last;
    try {
      selected = choices.find(p => p.id === localStorage.getItem(key)) || fresh;
      last = localStorage.getItem('today.lastFolder');
    } catch {}
    project.value = (folders.find(p => p.id === last) || folders.find(p => p.main) || folders[0])?.id || '';
    function update() {
      toggle.textContent = title(selected);
      folder.hidden = selected !== fresh || folders.length < 2;
    }
    update();
    toggle.onclick = () => {
      const open = sprintPicker !== toggle;
      closeMenus();
      if (!open) return;
      sprintPicker = toggle;
      toggle.setAttribute('aria-expanded', 'true');
      const filter = el('input', {type:'search', 'aria-label':'Filter sprints',
        placeholder:'Sprint number or words', autocomplete:'off'});
      people.replaceChildren(filter);
      filter.oninput = () => {
        people.querySelectorAll('button').forEach(row => row.remove());
        const words = filter.value.toLocaleLowerCase().trim().split(/\s+/);
        // Enter takes the first row, so a match comes before No sprint.
        for (const p of words[0] ? [...cards, fresh] : choices) {
          const haystack = (title(p) + ' ' + (p.goal || '')).toLocaleLowerCase();
          if (p !== fresh && !words.every(word => haystack.includes(word))) continue;
          const label = el('span', {class:'tc-label'}, el('strong', {}, title(p)));
          if (p.goal) label.append(el('small', {class:'tc-goal', title:p.goal}, p.goal));
          const row = choiceRow(label);
          row.setAttribute('aria-current', String(p === selected));
          row.onclick = () => {
            selected = p;
            try { localStorage.setItem(key, p.id) } catch {}
            update();
            closeMenus();
            toggle.focus();
          };
          people.append(row);
        }
        people.scrollTop = 0;
      };
      filter.oninput();
      openPeople();
      filter.focus();
    };
    return {toggle, folder, destination() {
      if (selected.number) return {sprint:selected.id};
      return project.value ? {project:project.value} : {};
    }};
  }

  let start = null, chatPrepared = false;
  async function prepareStart(a) {
    start = null;
    send.disabled = true;
    if (!view.can_start || account || a.running && fresh !== a.id) return unavailable('This agent is unavailable.');
    const res = await fetch('/api/today/chat/projects', {
      cache: 'no-store'
    });
    const projects = res.ok ? await res.json() : [];
    if (current()?.id !== a.id || current().seat && fresh !== a.id || current().busy || !launch.hidden) return;
    const picker = workPicker(a, projects);
    const consent = el('input', {
      type: 'checkbox',
      autocomplete: 'off'
    });

    launch.replaceChildren(el('span', {class:'tc-start'}, a.nick + (a.running ? ' has no session yet.' : ' is not running.') + ' Your message starts a session.'),
      el('span', {}, 'Sprint ', picker.toggle));
    if (view.phone) launch.append(el('small', {}, 'Unattended work stays on your computer.'));
    else launch.append(picker.folder, el('label', {}, consent, ' May work without asking me first'));
    let previous, requestID;
    launch.hidden = false;
    send.disabled = false;
    start = async () => {
      const text = input.value;
      if (!text.trim() || send.disabled || agent.disabled) return;
      const destination = picker.destination();
      closeMenus();
      status('Starting ' + a.nick + '…');
      const preparing = !chatPrepared && setTimeout(() => {
        status('Preparing the chat for the first time, this can take a little while');
      }, 1500);
      send.disabled = agent.disabled = true;
      epoch++;
      clearTimeout(timer);
      try {
        const attempt = JSON.stringify([a.name, destination, text]);
        if (view.phone && previous !== attempt) {
          requestID = Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-');
          previous = attempt;
        }
        const response = await fetch('/api/today/chat/session', {
          method: 'POST',
          headers: {
            'Content-Type': 'application/json'
          },
          body: JSON.stringify({
            name: a.memberName || a.name,
            ...destination,
            task: Array.from(text.trim()).slice(0, 140).join(''),
            ...(view.phone ? {request_id: requestID} : {unattended: consent.checked})
          })
        });
        const body = await response.json();
        clearTimeout(preparing);
        if (!response.ok) return status(body.error || 'Could not start this agent.', el('a', {
          href: '/team/'
        }, 'Team'));
        try {
          if (!view.phone) localStorage.setItem('today.lastFolder', body.folder || destination.project || '')
        } catch {}
        chatPrepared = true;
        launch.hidden = true;
        fresh = '';
        Object.assign(current(), {
          seat: body.seat,
          seats: [body.seat],
          running: true
        });
        send.disabled = false;
        await deliver((body.intro || '') + text, body.seat, undefined, text);
      } catch {
        clearTimeout(preparing);
        status('Could not confirm the start. Check Team before trying again.', el('a', {
          href: '/team/'
        }, 'Team'))
      } finally {
        send.disabled = agent.disabled = false;
        schedule(true)
      }
    };
  }

  function showFailed() {
    const failed = failures.get(key());
    if (!failed) return;
    const retry = button('retry', 'Try again');
    retry.onclick = () => deliver(failed.text, failed.seat, failed.id, failed.draft);
    const box = el('div', {
        class: 'tc-msg tc-owner tc-failed'
      }, failed.text,
      el('div', {
        class: 'tc-who'
      }, failed.reason || 'Could not send.', ' ', retry));
    list.querySelector('.tc-failed')?.remove();
    list.append(box);
    list.scrollTop = list.scrollHeight;
  }
  async function deliver(text, seat, id = Array.from(crypto.getRandomValues(new Uint32Array(4))).join(
    '-'), draft = text) {
    if (send.disabled || !seat || current()?.stopped || ended || !canWriteDirect()) return;
    if (loadAbort) { loadAbort.abort(); loadAbort = null; }
    send.disabled = agent.disabled = computer.disabled = true;
    epoch++;
    clearTimeout(timer);
    const contact = key();
    failures.delete(contact);
    list.querySelector('.tc-failed')?.remove();

    function failed(body) {
      if (input.value) drafts.write(input.value);
      remember({
        text,
        seat,
        id,
        draft,
        auto: !!body.offline
      });
      if (body.sign_in_required) failure(body);
      else {
        failures.set(contact, {
          draft,
          text,
          seat,
          id,
          reason: body.error
        });
        showFailed();
      }
      schedule(false, !!body.offline);
    }
    const sending = el('div', {
      class: 'tc-msg tc-owner'
    }, text, el('div', {
      class: 'tc-who'
    }, 'Sending…'));
    // Do not offer words again that may have arrived; a failed send puts them back.
    // Other words in the box are a draft of their own and stay kept.
    drafts.write(input.value === draft ? '' : input.value);
    list.append(sending);
    list.scrollTop = list.scrollHeight;
    notice.replaceChildren();
    try {
      if (account) remember({
        text,
        seat,
        id,
        draft,
        auto: true
      });
      const res = await request({
        op: 'send',
        text,
        seat,
        id
      });
      if (account) computers(res);
      if (!res.ok) {
        failed(await res.json().catch(() => ({})));
        return;
      }
      remember(null);
      if (seat === 'assistant') boards?.sent();
      if (input.value === draft) input.value = '';
      drafts.write(input.value);
      await load();
      schedule(true);
    } catch {
      failed({
        offline: true,
        error: 'Could not reach Bashy.'
      })
    } finally {
      sending.remove();
      send.disabled = agent.disabled = computer.disabled = false
    }
  }
  input.oninput = () => {
    drafts.write(input.value);
    drawMentionNote();
    if (pending && input.value !== pending.text) remember(null)
  };
  input.onkeydown = e => {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      form.requestSubmit()
    }
  };
  // No file or media goes into a conversation: a link or a path is sent as text.
  window.bashyRefuseFiles?.(input, text => status(text));
  form.onsubmit = e => {
    e.preventDefault();
    const text = input.value;
    if (!text.trim() || send.disabled || agent.disabled) return;
    if (roomMode === 'room' && activeRoom?.id) {
      if (roomEnded(activeRoom) || !canWriteRooms()) return;
      return postToRoom(activeRoom.id, text);
    }
    if (roomMode === 'compose') {
      if (!canWriteRooms()) return;
      if (!composeTo.length) {
        status('Choose at least one team member in To.');
        return;
      }
      if (isGroupCompose()) return createAndSendRoom(text);
      const single = findAgentByMember(composeTo[0]);
      drafts.set(composeDraftKey(), '');
      priorRoom = null;
      roomRecipientsOpen = false;
      roomMode = '';
      composeTo = [];
      composeCc = [];
      recipients.hidden = true;
      recipientsSig = '';
      newMsgBtn.setAttribute('aria-expanded', 'false');
      if (single && single.id !== active) {
        replying.onclick();
        fresh = '';
        closeViewer();
        active = single.id;
      }
      rendered = '';
      if (people.hidden) renderAgents();
      const target = current();
      if (target && !target.one_shot && !target.busy && !target.stopped && !ended && !target.seat) {
        input.value = text;
        drafts.write(text);
        draw();
        prepareStart(target).catch(() => { if (active === target.id) unavailable('Could not load sprints.'); });
        return;
      }
      draw();
    }
    if (!canWriteDirect()) return;
    const a = current();
    if (a?.one_shot || a?.stopped || ended) return;
    if (!a) {
      if (view.phone) return;
      if (view.needs_assistant) return agent.click();
      return deliver(text, 'assistant', pending?.text === text ? pending.id : undefined)
    }
    if (replying.dataset.update) {
      const update = replying.dataset.update;
      replying.onclick();
      return deliver(text, update);
    }
    if (!a.seat || fresh === a.id) return start?.();
    const previous = failures.get(key()) || pending;
    if (previous?.seat === a.seat && previous.draft === text)
      return deliver(previous.text, a.seat, previous.id, text);
    deliver(text, a.seat, previous?.seat === a.seat && previous.text === text ? previous.id : undefined);
  };
  load();
})();
