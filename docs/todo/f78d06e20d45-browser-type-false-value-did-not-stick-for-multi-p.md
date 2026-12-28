---
id: f78d06e20d45
kind: bug
title: 'browser type: false ''value did not stick'' for multi-paragraph text in a rich-text editor'
seq: 3186
status: done
priority: p2
labels:
    - browser
created: 2026-12-24T23:37:26.259439Z
assignee: pool-6xco5cnt72iyfaix
sprint: 978
sprint_id: 8e5afc09-2c46-5e7d-99af-d23d45ee454d
sprint_title: 'Browser fixes: bashy browser reports what really happened'
closed: 2026-12-28T11:49:03.395881Z
closed_by: pool-6xco5cnt72iyfaix
submitted_by: pool-6xco5cnt72iyfaix
submitted: 2026-12-27T21:49:07.337128Z
---

Seen by an agent, 2026-12-24, extension 0.12.0 (tab id shortened, text replaced):

    bashy browser --mode live --browser chrome --id TAB type '#workspace div[role="textbox"]' "$(cat comment.txt)"

comment.txt: three paragraphs separated by one blank line each.

Expected: "typed", exit 0.
Got: exit 1, `type: value did not stick on <div> ... (synthetic and trusted input)`. The text was entered correctly: a screenshot showed three paragraphs with one blank line between them, and it was submitted as is. A one-line value in the same kind of editor on the same page returned "typed".

Difference in the error's own output: wanted "\n\n" between paragraphs, field shows "\n\n\n\n\n". Likely cause, not confirmed in the code: the read-back compares the editor's rendered text, where each paragraph block adds newlines, with the plain input.

Task: posting a LinkedIn comment through live mode.

Impact: a caller that trusts the error may type again or give up on a correct fill.

Suggested check: for contenteditable targets, compare with runs of newlines normalised, and keep failing on missing, changed or duplicated text. Tests on a local fake editor: a three-paragraph fill passes; a truncated and a doubled fill still fail.
