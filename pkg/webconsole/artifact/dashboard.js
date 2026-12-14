// One feed per page. On /sprint/ the full board already owns the stream.
(() => {
  const base = new URL(".", document.currentScript.src);
  const subscribers = new Set();
  let current, stream, generation = 0;
  const widgets = new Set(["work", "sessions", "quota", "resources", "steward"]);
  const url = path => new URL("api/sprint" + path, base);
  async function read(path) {
    const response = await fetch(url(path));
    if (!response.ok) throw new Error("Board unavailable");
    return response.json();
  }
  // The first 25 rows alone can hide a whole sprint or a quota account.
  async function expand(panel) {
    if (!widgets.has(panel.id) || panel.row_total <= (panel.rows || []).length) return panel;
    const rows = [...(panel.rows || [])];
    while (rows.length < panel.row_total) {
      const page = await read("/panel/" + panel.id + "?limit=2000&offset=" + rows.length);
      if (!page.rows?.length) break;
      rows.push(...page.rows);
    }
    return {...panel, rows};
  }
  async function publish(board) {
    const seq = ++generation;
    try {
      board ??= await read("");
      const panels = await Promise.all((board.panels || []).map(expand));
      if (seq !== generation) return;
      current = {...board, panels};
      subscribers.forEach(callback => callback(current));
    } catch {
      document.dispatchEvent(new Event("bashy-board-unavailable"));
    }
  }
  window.bashyBoard = {
    publish,
    rows(board, id) {
      const panel = board.panels?.find(p => p.id === id);
      return (panel?.rows || []).map(row => Object.fromEntries(
        panel.columns.map((name, i) => [name.toLowerCase(), row[i] ?? ""])));
    },
    subscribe(callback) {
      subscribers.add(callback);
      if (current) callback(current);
      if (!stream && !document.querySelector("#bd-page")) {
        stream = new EventSource(url("/stream"));
        stream.addEventListener("snapshot", e => publish(JSON.parse(e.data).board));
        stream.addEventListener("diff", () => publish());
        stream.onerror = () => publish();
      }
      return () => {
        subscribers.delete(callback);
        if (!subscribers.size) { stream?.close(); stream = null; }
      };
    }
  };
})();
