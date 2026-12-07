# Unknown flags: refused, explained, counted

An agent writes a command from what it knows, and sometimes writes a flag
the tool does not have. The tool does not guess and does not run: a
mistyped `--dry-run` or `--profile` must never do something else. It stays
a usage error, and the refusal is made to cost one round trip.

Scope: yoke tools and bashy's own verbs. The classic shell and the POSIX
commands are outside it; their messages and semantics do not change.

## What the error says

A bashy-native tool (`browser`, `fetch`, `lens`, `db`, …) names the nearest
flag and prints the corrected command, ready to run:

```
browser: unknown flag: --porfile
browser: nearest flag is --profile; run: bashy browser --mode live --profile 2 tabs
browser: nothing ran. The wish for --porfile is recorded in ~/.bashy/wishes/flags.jsonl
```

The nearest flag is, in order: the same name in another style or spelling
(`dryrun`, `dry_run`, `dryRun` for `--dry-run`; `colour` for `--color`,
`normalise` for `--normalize`), a name the written one shortens or
lengthens by a little, a name within a third of its length in edits. With
no near flag the error names `TOOL --help`. A unique abbreviation
(`--profil`) is not an error: the parser accepts it.

A tool that stands in for an existing program (`tar`, `jq`, `gzip`, `tree`,
`which`, …) is written from what the agent knows of the real one, in
whichever dialect (GNU, BSD, POSIX, another shell's builtin). Its unknown
flag is not treated as a misspelling and no other flag is suggested. The
error keeps its text, counts the flag, and names the command that asks for
it to be added:

```
tar: unknown flag: --exclude-vcs
tar: --exclude-vcs is recorded as a missing flag (asked 3 time(s) on this host) in ~/.bashy/wishes/flags.jsonl
tar: if the real tar has --exclude-vcs, have it added: bashy shape wish bashy 'tar: accept --exclude-vcs as the real tar does'
```

A flag the stand-in knows by name and refuses ("--exclude-vcs is not
supported by pure-Go coreutils") is counted and answered the same way.

A flag the real program documents and the stand-in refuses is a top-priority
defect; the count shows which ones are met most.

## The wish log

`$BASHY_HOME/wishes/flags.jsonl` (default `~/.bashy`), one JSON object a
line: `at`, `tool`, `flag`, `nearest`, and `flags` (the flag names of the
command line). Values and operands are never written: they can be secrets.
Recording never fails a command, and a Go test binary that set no
`BASHY_HOME` records nothing. Nothing is built on one sighting; the
counts show which wishes recur:

```sh
jq -s 'group_by(.tool+" "+.flag) | map({tool:.[0].tool, flag:.[0].flag, n:length}) | sort_by(-.n)' ~/.bashy/wishes/flags.jsonl
```

## For tool authors

Call `flagwish.Parse` (or `ParseSub` for a sub-verb) in place of
`tool.Parse` in a bashy-native tool, and `flagwish.ParseUpstream` (and
`flagwish.NotSupported` for `tool.NotSupported`) in a stand-in for a real
program. A cobra verb gets the same error from
`flagwish.Cobra(root, argv)` called before `Execute`; bashy calls it for
every verb it mounts and every adapter it runs, so a verb needs nothing of
its own. A cobra verb keeps the exit status it had.
