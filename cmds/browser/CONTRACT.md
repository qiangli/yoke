# browser: the site rule before a fill

| ID | Promise | Go test |
|----|---------|---------|
| BR-S1 | `type` and `select` ask `bashy apps may-fill` for the page first and go on only for `fill`; otherwise exit 8, `siterule:sheet` or `siterule:api`, and the command to run instead. An unreadable address or rule refuses. Loopback, `file:`, `data:` and `about:` pages are not asked about. Nothing clicks or presses a key | TestSiteRuleBeforeFill |
| BR-S2 | The page asked about is the tab the action addresses; a doubtful match refuses | TestSiteRuleAddressedTab |
