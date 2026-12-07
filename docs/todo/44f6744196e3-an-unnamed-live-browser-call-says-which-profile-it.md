---
id: 44f6744196e3
kind: enhancement
title: An unnamed live browser call says which profile it reached when several are connected
seq: 3173
status: done
priority: p2
created: 2026-12-07T05:37:11.534446Z
closed: 2026-12-07T05:37:13.455559Z
---

Decision taken for the owner's open question (2026-12-06): the call keeps working (failing it would break every existing no-flag call on a machine with Chrome and Edge), and the CLI prints one stderr line naming the profile reached and the flags for the others; /hubs and hub status mark the default.
