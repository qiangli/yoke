// "Show private" (Sprint and Team pages): on by default, remembered in this
// browser. Off, the owner looks at the VISITOR facet of the same records.
//
// This file is the first script of those two pages. While the switch is off
// it adds facet=visitor to EVERY request the page makes to the console's
// records (fetch, event stream, socket), whichever script makes it. The
// server filters a record that has a visitor view and answers 404 for one
// that has none, so nothing private reaches the page to be hidden here.
// It is a view for showing the page, not an access right.
(() => {
  const STORE = "bashy.showPrivate";
  const shown = () => {
    try { return localStorage.getItem(STORE) !== "0"; } catch (_) { return true; }
  };
  const facet = () => (shown() ? "owner" : "visitor");
  // The facet is fixed for the life of the document: the switch reloads the
  // page, so no record, selection or late answer of the other view survives.
  const mine = facet();
  const withFacet = (input) => {
    if (mine === "owner") return input;
    let u;
    try { u = new URL(typeof input === "string" || input instanceof URL ? input : input.url, document.baseURI); } catch (_) { return input; }
    const host = u.host === location.host;
    if (!host || !/(^|\/)api\//.test(u.pathname)) return input;
    u.searchParams.set("facet", mine);
    if (typeof input === "string" || input instanceof URL) return u.href;
    return new Request(u.href, input);
  };
  if (mine !== "owner") {
    document.documentElement.dataset.facet = mine;
    // The bar of requests and the day's figures have no visitor view (404):
    // they are taken out of the document, as a framed page does.
    document.addEventListener("DOMContentLoaded", () => {
      for (const id of ["top-stats", "top-strip"]) document.getElementById(id)?.remove();
    });
    const realFetch = window.fetch.bind(window);
    window.fetch = (input, init) => realFetch(withFacet(input), init);
    for (const name of ["EventSource", "WebSocket"]) {
      const Real = window[name];
      if (!Real) continue;
      window[name] = new Proxy(Real, { construct: (T, args) => new T(withFacet(String(args[0])), ...args.slice(1)) });
    }
  }
  window.bashyFacet = {
    current: mine,
    shown,
    // bind makes a checkbox the switch.
    bind(box) {
      if (!box) return;
      box.checked = mine === "owner";
      box.addEventListener("change", () => {
        try { localStorage.setItem(STORE, box.checked ? "1" : "0"); } catch (_) {}
        location.reload();
      });
    },
  };
})();
