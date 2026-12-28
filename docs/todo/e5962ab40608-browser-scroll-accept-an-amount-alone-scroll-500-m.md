---
id: e5962ab40608
kind: enhancement
title: 'browser scroll: accept an amount alone (''scroll 500'' means down 500)'
seq: 3185
status: done
priority: p3
labels:
    - browser
created: 2026-12-24T23:32:10.138816Z
assignee: pool-6xco5cnt72iyfaix
sprint: 978
sprint_id: 8e5afc09-2c46-5e7d-99af-d23d45ee454d
sprint_title: 'Browser fixes: bashy browser reports what really happened'
closed: 2026-12-28T11:49:04.541567Z
closed_by: pool-6xco5cnt72iyfaix
submitted_by: pool-6xco5cnt72iyfaix
submitted: 2026-12-27T21:49:09.860954Z
---

Typed by an agent, 2026-12-24 (tab id shortened):

    bashy browser --mode live --browser chrome --id TAB scroll 500

Expected: the page scrolls down 500. Help says a scroll with no target goes "default down 500", so a bare number read as an amount.
Got: exit 2, `scroll: unknown direction "500"; expected one of: up, down (a target selector goes third: scroll [up|down] [amount] SELECTOR)`.

Task: posting a LinkedIn comment through live mode; scrolling to the filled comment box to check it by screenshot before submitting.

Impact: small. The error named the right order, and the screenshot already showed the box.

Wish: when the first operand is a bare integer, take it as the amount with direction down. One sighting; nothing to build until it recurs.
