# Local command history (v1)

The command path records one OpenTelemetry span per dispatched shell command or
registered adapter invocation. The existing OTEL file spool is the local
history store. It is bounded at 64 MiB (128 MiB hard ceiling), and an export
that cannot acquire its lock drops observably. No new store or network route is
introduced. `OTEL_TRACES_EXPORTER=none` disables recording. A network exporter
is used only when the person configures the standard OTEL endpoint or exporter.

`bashy stats history --json` and `bashy otel query history` return
`bashy-stage-history-v1`, with `rows` keyed by `command`, `verb`, `stage`, and
`door`. Each row has `runs`, `failures`, `failure_rate`, `timeouts`, `anomalies`, `last_run`,
`requests`, `candidates`, `cache_hits`, `builds_started`, `builds_passed`,
`builds_registered`, and `duration: {runs, median_ms, p90_ms}`. `bashy stats history-export`
emits one safe JSON line per retained invocation. An empty row set means no
history yet. Queries inspect at most the newest 4 MiB of the spool, so old
records can expire before spool rotation. The estimate uses the nearest-rank
90th percentile and lower middle median of those recent records.
`bashy otel history-remove --command app-NAME` removes only that registered
app command's records under the spool lock. The generic `apps` discovery and
build aggregates remain available to estimate future work.

A Bash# skill can report one completed stage without linking a telemetry
package: `bashy otel stage --command apps --verb discover --name query
--door search --duration-ms 900 --requests 1`. The `stages` subcommand takes
a JSON array of at most 256 such events (64 KiB input) to amortize process
startup. Registered adapters pass a parent trace context to the child so its
stage spans join the invocation trace. The stage and door vocabulary is
validated before a span is created. Stage records use the same spool and
history queries.

The new invocation span allow-list is `cmd.name`, `cmd.verb`,
`cmd.duration_ms`, `cmd.exit_code`, and `run.anomaly`. Stage spans add
`stage.name`, `door.id`, `cmd.timeout` and numeric request, candidate, cache
hit and build counters. The spool also supplies
trace IDs, timestamps, span duration, status and OTEL resource metadata.
Argument values, directories, query text, profile fields, tokens and digests
are excluded from these new records and their history export. The existing
`exec` span retains its redacted `cmd.argv` so command and flag shape remain
answerable; it is separate from the strict history projection. A command name is reduced to a short filename identifier; verb
values come from a fixed vocabulary. The process-local anomaly sketch keeps
at most 32 durations for each of 256 commands. It flags a run above its prior
90th percentile or a failure when the prior failure rate is below 10%, after
five samples. Contention drops sketch updates and increments
`DroppedRunSamples`; it does not delay the command. Spool drops retain their
existing `telemetry.spool.dropped` counters.
The bounded history projection applies the same rule across short-lived stage
reporter processes, so `history-export` and `stats history` include stage
outlier flags even when a reporter had no process-local prior samples.

The recording overhead gate uses a 10 ms typical command, with a 100 µs
limit per trivial command (1%) and therefore also below the 1 ms fastest
command limit. It compares the middleware against the no-op provider with
the production batch processor. The history query is explicit and is never
run on the command recording path.
