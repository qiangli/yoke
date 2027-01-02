---
id: 874c6d5c79ac
kind: bug
title: A failing unit on a draft page must not cover the editing bar with the repair dialog
seq: 3197
status: todo
priority: p2
labels:
    - app
reporter: genie1
created: 2027-01-02T11:07:35.518016Z
sprint: 1005
sprint_id: 1089dc33-1515-5c1c-ad7b-4039f1230ad8
sprint_title: 'Today header and panes: next improvements'
---

On a draft (edit session) or preview page, an app api call that answers 5xx with an incident id opened the live 'Something broke' repair dialog. It covers the whole page, the editing bar included, so a click on Undo lands on the dialog. It appears only after the draft page is swapped in place (after a wish, undo or redo): the app's script then calls its unit through the component's wrapped fetch. genie.js already says only live pages report. Found through TestDOMGenieEditSession, which is red where bashy is not on PATH (the notes unit cannot start); same in rc.72. Still open after the page-side fix: the server records an incident, and may start a repair, for a failing unit of a draft or preview revision (serveTree passes the served commit as baseRev whatever the mount).
