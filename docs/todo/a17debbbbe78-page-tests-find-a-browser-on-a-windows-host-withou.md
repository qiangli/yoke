---
id: a17debbbbe78
kind: test
title: Page tests find a browser on a Windows host without Chrome (use Edge, or the named browser)
seq: 3172
status: done
priority: p2
created: 2026-12-07T05:37:11.134088Z
closed: 2026-12-07T05:37:11.898633Z
---

Root cause (environment met by a test gap): the page tests launch chromedp's default browser; on the Windows test host no Chrome is installed, so 31 page/guard tests failed with 'google-chrome: executable file not found'. Fix: the tests use BASHY_BROWSER_EXT_CHROME when set, else on Windows with no Chrome the installed Edge.
