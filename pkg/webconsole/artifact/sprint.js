// Read-only route shared by Steward and the sprint board.
(() => {
  const priority = ["owner", "supervisor", "reviewer", "manager", "nobody"];
  const rank = row => priority.indexOf(row.waiting_on || "nobody");
  const oldest = (a, b) => Number(b.age_seconds) - Number(a.age_seconds);

  function age({age_seconds: seconds}) {
    if (seconds === "" || seconds == null) return "—";
    if (seconds < 60) return seconds + "s";
    if (seconds < 3600) return Math.floor(seconds / 60) + "m";
    if (seconds < 86400) return Math.floor(seconds / 3600) + "h";
    return Math.floor(seconds / 86400) + "d";
  }

  function el(tag, text) {
    const node = document.createElement(tag);
    if (text !== undefined) node.textContent = text;
    return node;
  }

  function state(row) {
    const label = el("span");
    label.className = "route-state";
    label.append(el("strong", row.stage), " · " + age(row), el("span", "Waiting on " + row.waiting_on));
    return label;
  }

  function sprintRow(row, stories) {
    const details = el("details");
    details.dataset.sprint = row.sprint;
    const summary = el("summary");
    const title = el("span");
    title.append(el("strong", row.id + " " + row.title));
    const roles = ["supervisor", "manager", "reviewer"]
      .map(role => role + " " + (row[role] || "—"));
    title.append(el("small", roles.join(" · ")));
    summary.append(title, state(row));
    details.append(summary);
    for (const story of stories) {
      const line = el("div");
      line.dataset.story = story.id;
      const name = el("span");
      name.append(el("code", story.id), " " + story.title);
      line.append(name, state(story));
      details.append(line);
    }
    if (!stories.length) details.append(el("small", "No stories"));
    return details;
  }

  customElements.define("bashy-sprint", class extends HTMLElement {
    connectedCallback() {
      this.innerHTML = `
        <style>
          bashy-sprint { display:block; container-type:inline-size; color:var(--foreground); background:var(--card); border:1px solid var(--border); border-radius:12px; padding:12px; font-size:13px; line-height:1.45; overflow-wrap:anywhere }
          bashy-sprint .route-head, bashy-sprint .route-commands { display:flex; flex-wrap:wrap; align-items:center; gap:6px 12px }
          bashy-sprint .route-head { margin-bottom:8px }
          bashy-sprint .route-head strong { font-size:15px }
          bashy-sprint small, bashy-sprint .route-state span { display:block; color:var(--muted-foreground); font-size:12px }
          bashy-sprint code { color:var(--muted-foreground); font-size:11px; white-space:normal }
          bashy-sprint [data-light] { font:inherit; cursor:pointer; border:1px solid currentColor; border-radius:8px; color:var(--warn,var(--primary)); background:transparent; padding:3px 8px }
          bashy-sprint [data-light]::before { content:"● "; }
          bashy-sprint [data-light] code { display:block }
          bashy-sprint details, bashy-sprint .route-commands { border-top:1px solid var(--border) }
          bashy-sprint summary, bashy-sprint [data-story] { display:grid; grid-template-columns:1fr auto; align-items:center; gap:4px 12px; padding:8px 0 8px 18px }
          bashy-sprint summary { position:relative; cursor:pointer; list-style:none }
          bashy-sprint summary::-webkit-details-marker { display:none }
          bashy-sprint summary::before { position:absolute; left:2px; content:"›"; color:var(--primary); font-size:20px }
          bashy-sprint details[open] summary::before { transform:rotate(90deg) }
          bashy-sprint summary:hover, bashy-sprint [data-story] { background:var(--background) }
          bashy-sprint [data-story] { padding-right:6px; border-top:1px solid var(--border) }
          bashy-sprint .route-state { text-align:right; font-variant-numeric:tabular-nums }
          bashy-sprint .route-state strong { color:var(--primary) }
          bashy-sprint .route-commands { padding-top:8px }
          @container (max-width:440px) {
            bashy-sprint summary, bashy-sprint [data-story] { grid-template-columns:1fr }
            bashy-sprint .route-state { text-align:left }
            bashy-sprint .route-state span { display:inline; margin-left:8px }
          }
        </style>
        <div class="route-head">
          <strong>Route</strong><code>bashy sprint board</code>
          <button type="button" data-light="review" hidden></button>
          <button type="button" data-light="blocked" hidden></button>
        </div>
        <div class="route-list"></div>
        <div class="route-commands">
          <code>bashy sprint handoff N --to SEAT --reviewer SEAT</code>
          <code>bashy sprint wait N --for handback</code>
          <code>bashy sprint accept N STORY</code>
        </div>
        <small>Ask in chat to add or close a story.</small>`;
      this.unsubscribe = window.bashyBoard.subscribe(board => this.render(window.bashyBoard.rows(board, "work")));
    }

    disconnectedCallback() {
      this.unsubscribe?.();
    }

    light(key, title, rows, command) {
      const button = this.querySelector('[data-light="' + key + '"]');
      button.dataset.count = rows.length;
      button.hidden = !rows.length;
      if (!rows.length) return;
      rows.sort(oldest);
      button.replaceChildren(title + " · " + rows.length + " · oldest " + age(rows[0]), el("code", command));
      button.onclick = () => {
        const affected = new Set(rows.map(row => row.sprint));
        const matches = [...this.querySelectorAll("details")].filter(d => affected.has(d.dataset.sprint));
        for (const details of matches) details.open = true;
        matches[0]?.querySelector("summary").focus();
      };
    }

    render(rows) {
      const sprints = [], stories = new Map();
      for (const row of rows) {
        if (!row.sprint || row.sprint === "0") continue;
        if (row.id === "#" + row.sprint) {
          sprints.push(row);
        } else {
          if (!stories.has(row.sprint)) stories.set(row.sprint, []);
          stories.get(row.sprint).push(row);
        }
      }
      sprints.sort((a, b) => rank(a) - rank(b) || oldest(a, b));
      const list = this.querySelector(".route-list");
      const expanded = new Set([...list.querySelectorAll("details[open]")].map(d => d.dataset.sprint));
      const focused = list.contains(document.activeElement) && document.activeElement.closest("details");
      const review = [];
      const items = sprints.map(row => {
        const children = stories.get(row.sprint) || [];
        review.push(...children.filter(story => story.stage === "submitted" && story.waiting_on === "reviewer"));
        const item = sprintRow(row, children);
        item.open = expanded.has(row.sprint);
        return item;
      });
      list.replaceChildren(...items);
      if (!items.length) list.append(el("p", "No sprints in flight"));
      if (focused) items.find(d => d.dataset.sprint === focused.dataset.sprint)?.querySelector("summary").focus({preventScroll:true});
      this.light("review", "Waiting for review", review, "bashy sprint accept N STORY");
      this.light("blocked", "Blocked", rows.filter(row => row.stage === "blocked"), "bashy sprint wait N --for blocked");
    }
  });
})();
