// Shared round Today-chat link for Team and Messages.
window.bashyChatLink = function chatLink(target, members, onOpen) {
  const list = Array.isArray(members) ? members : [];
  const name = typeof target === 'string' ? target : target && target.name;
  if (!name || name === 'all') return null;
  // A duplicate one-shot must not hide an interactive session.
  let m = list.find(x => x && x.name === name && x.window && !x.one_shot);
  if (!m) {
    if (typeof target === 'string') {
      m = list.find(x => x && x.name === name && !x.one_shot) ||
          list.find(x => x && x.name === name && x.window) ||
          list.find(x => x && x.name === name);
    } else {
      m = target;
    }
  }
  if (!m || (!m.window && !m.agent_key)) return null;

  const label = 'Open chat with ' + (m.nick || m.name);
  const link = document.createElement('a');
  link.className = 'conversation-link tm-chat';
  link.title = label;
  link.setAttribute('aria-label', label);

  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.9');
  svg.setAttribute('stroke-linecap', 'round');
  svg.setAttribute('stroke-linejoin', 'round');
  const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  path.setAttribute('d', 'M21 15a4 4 0 0 1-4 4H8l-5 3V7a4 4 0 0 1 4-4h10a4 4 0 0 1 4 4z');
  svg.append(path);
  link.append(svg);

  const u = new URL('today/', document.baseURI);
  u.searchParams.set('seat', m.window ? 'window:' + m.window : 'member:' + m.agent_key);
  link.href = u.href;
  link.onclick = (e) => {
    e.stopPropagation();
    try {
      sessionStorage.setItem('today.chat', 'open');
      sessionStorage.setItem('today.beside', location.pathname);
      if (onOpen) onOpen();
    } catch {}
  };
  return link;
};
