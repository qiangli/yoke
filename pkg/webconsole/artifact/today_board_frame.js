(() => {
  const send = message => parent.postMessage(message, '*');
  const root = document.querySelector('main');
  window.addEventListener('message', e => {
    const data = e.data;
    if (e.source !== parent || !data || data.read_only !== true) return;
    if (data.op === 'sprint' && window.drawSprints) window.drawSprints(data);
    if (data.op === 'team' && window.drawTeam) {
      window.drawTeam(data);
      const host = document.querySelector('footer');
      if (!data.members.length || !data.sprint_ids.length) return host.replaceChildren();
      if (host.dataset.options === JSON.stringify([data.members.map(m => m.name), data.sprint_ids])) return;
      host.dataset.options = JSON.stringify([data.members.map(m => m.name), data.sprint_ids]);
      const member = document.createElement('select'), sprint = document.createElement('select');
      member.setAttribute('aria-label', 'Member');
      sprint.setAttribute('aria-label', 'Sprint');
      for (const m of data.members) member.add(new Option(m.name, m.name));
      for (const id of data.sprint_ids) sprint.add(new Option('#' + id, id));
      const ask = document.createElement('a');
      ask.href = '#';
      ask.textContent = 'Ask in chat';
      ask.onclick = event => {
        event.preventDefault();
        send({type:'ask-in-chat', member:member.value, sprint:Number(sprint.value)});
      };
      host.replaceChildren('Assign ', member, ' to ', sprint, ask);
    }
  });
  new ResizeObserver(() => send({type:'height',height:Math.ceil(root.getBoundingClientRect().height)})).observe(root);
  send({type:'ready'});
})();
