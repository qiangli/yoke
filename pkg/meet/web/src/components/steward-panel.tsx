import { useCallback, useEffect, useRef, useState } from "react"
import { Play, RefreshCw, Repeat, Square } from "lucide-react"

import { AgentBadge } from "@/components/agent-badge"
import { Button } from "@/components/ui/button"
import { ApiError, getSteward, postDM, startSteward, stopSteward } from "@/lib/api"
import { plainBadgeText } from "@/lib/board"
import type { StewardStatus } from "@/lib/contracts"

/**
 * The Steward window's control bar, shown above the private steward chat.
 *
 * It shows the seat and the agent behind @steward, and drives the steward:
 * Switch types the chat's own `switch to AGENT` command (one path, one owner
 * gate). Stop asks for a handoff note and keeps the seat. Start only needs
 * a typed epoch when the host cannot reuse that seat.
 * Closing this window changes nothing: the steward runs on its own.
 */
export function StewardPanel({ autoStart = false }: { autoStart?: boolean }) {
  const [status, setStatus] = useState<StewardStatus | null>(null)
  const [agent, setAgent] = useState("")
  const [confirm, setConfirm] = useState("")
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState("")
  const [error, setError] = useState("")
  const [actionError, setActionError] = useState("")
  const autoTried = useRef(false)

  const refresh = useCallback(async () => {
    try {
      const st = await getSteward()
      setStatus(st)
      setError("")
      setAgent((prev) => prev || st.agents.find((a) => a.current)?.name || st.agents[0]?.name || "")
    } catch (err) {
      setError(err instanceof ApiError ? err.message : String(err))
    }
  }, [])

  useEffect(() => {
    void refresh()
    const timer = window.setInterval(() => void refresh(), 5000)
    return () => window.clearInterval(timer)
  }, [refresh])

  const act = async (label: string, fn: () => Promise<string>) => {
    setBusy(true)
    setActionError("")
    setNote("")
    setError("")
    try {
      const message = await fn()
      setNote(message || `${label} requested`)
    } catch (err) {
      setActionError(err instanceof ApiError ? err.message : String(err))
    } finally {
      setBusy(false)
      void refresh()
    }
  }

  // THE STEWARD IS MEANT TO BE ON. Opening the Steward app starts a stopped
  // steward in the background, once, on the agent last chosen, unless the
  // person stopped it on purpose; then only their Start brings it back.
  useEffect(() => {
    if (!autoStart || autoTried.current || !status) return
    if (status.running || status.stopped_by_user || status.busy) return
    autoTried.current = true
    void act("auto-start", () => startSteward("", "", true))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [autoStart, status])

  const running = status?.running ?? false
  const seat = status?.seat ?? "…"
  const current = status?.agent ?? ""
  const currentBadge = status?.badge ?? status?.agents.find((a) => a.name === current)?.badge
  const selectedAgent = status?.agents.find((a) => a.name === agent)
  const pending = status?.busy
  const kept = status?.seat_kept
  const outcome = status?.start_outcome
  const failure = !running && outcome && !outcome.ok ? outcome : null
  const warning = actionError || error || (failure && (failure.detail || "Steward start failed"))

  return (
    <section
      aria-label="Steward controls"
      className="flex shrink-0 flex-wrap items-center gap-2 border-b border-border/70 bg-muted/30 px-3 py-2 text-[12px] sm:px-5"
    >
      <span className="flex flex-wrap items-center gap-1.5" data-key={`steward-current:${current}`}>
        <span
          aria-hidden="true"
          className={`size-2 rounded-full ${running ? "bg-emerald-500" : "bg-zinc-400"}`}
        />
        <strong data-testid="steward-state">
          {running ? "Running" : status?.stopped_by_user ? "Stopped by you" : "Stopped"}
        </strong>
        {running && current && (
          <>
            <span className="text-muted-foreground">on {currentBadge?.name || current}</span>
            <AgentBadge badge={currentBadge} rowKey={`steward-current:${current}`} />
          </>
        )}
        <span className="text-muted-foreground">
          · seat {seat}
          {status?.epoch ? ` (epoch ${status.epoch})` : ""}
          {pending ? ` · ${pending} in progress` : ""}
        </span>
      </span>

      <span className="flex-1" />

      <label className="sr-only" htmlFor="steward-agent">
        Agent
      </label>
      <select
        className="h-7 max-w-[220px] rounded-md border border-border bg-background px-2 text-[12px]"
        disabled={busy || !status?.agents.length}
        id="steward-agent"
        onChange={(e) => setAgent(e.target.value)}
        title={running ? "bashy steward switch AGENT" : "bashy steward start --agent AGENT"}
        value={agent}
      >
        {status?.agents.map((a) => {
          const meta = a.badge
            ? [a.badge.about, plainBadgeText(a.badge)].filter(Boolean).join(" · ")
            : a.tool || ""
          return (
            <option key={a.name} value={a.name}>
              {a.badge?.name || a.name}
              {meta ? ` (${meta})` : ""}
              {a.current ? " · current" : ""}
            </option>
          )
        })}
      </select>
      {selectedAgent?.badge && (!running || selectedAgent.name !== current) && (
        <AgentBadge
          badge={selectedAgent.badge}
          rowKey={`steward-choice:${selectedAgent.name}`}
        />
      )}

      {running ? (
        <>
          <Button
            disabled={busy || !agent || agent === current || !!pending}
            onClick={() => act("switch", () => postDM("steward", `switch to ${agent}`).then(() => ""))}
            size="sm"
            title={`bashy steward switch ${agent} · The current agent writes its handoff note first`}
            variant="secondary"
          >
            <Repeat className="size-3.5" />
            Switch
          </Button>
          <Button
            disabled={busy || !!pending}
            onClick={() => act("stop", stopSteward)}
            size="sm"
            title="bashy steward stop · Ask for a handoff note, then stop and keep the seat"
            variant="outline"
          >
            <Square className="size-3.5" />
            Stop
          </Button>
        </>
      ) : (
        <>
          {status && !kept && (
            <>
              <label className="text-muted-foreground" htmlFor="steward-confirm">
                Type {status.epoch ?? 0} to take the seat
              </label>
              <input
                autoComplete="off"
                className="h-7 w-14 rounded-md border border-border bg-background px-2 text-[12px]"
                disabled={busy}
                id="steward-confirm"
                inputMode="numeric"
                title="bashy steward window start --confirm EPOCH"
                onChange={(e) => setConfirm(e.target.value)}
                value={confirm}
              />
            </>
          )}
          <Button
            disabled={busy || !status || !!pending || (!kept && confirm.trim() === "")}
            onClick={() =>
              act("start", async () => {
                const message = await startSteward(agent, kept ? "" : confirm)
                setConfirm("")
                return message
              })
            }
            size="sm"
            title="bashy steward start · Start the steward on the selected agent"
          >
            <Play className="size-3.5" />
            Start
          </Button>
        </>
      )}

      <Button
        aria-label="Refresh steward status"
        disabled={busy}
        onClick={() => void refresh()}
        size="icon-sm"
        title="bashy steward window status"
        variant="ghost"
      >
        <RefreshCw className="size-3.5" />
      </Button>

      {(warning || note || status?.detail) && (
        <p
          className={`basis-full text-[11px] ${warning ? "text-destructive" : "text-muted-foreground"}`}
          role={warning ? "alert" : "status"}
        >
          {warning || note || status?.detail}
          {!actionError && !error && failure?.fix && <> <code>{failure.fix}</code></>}
        </p>
      )}
    </section>
  )
}
