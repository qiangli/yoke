import { useCallback, useEffect, useRef, useState } from "react"
import { Play, RefreshCw, Repeat, Square } from "lucide-react"

import { Button } from "@/components/ui/button"
import { ApiError, getSteward, postDM, startSteward, stopSteward } from "@/lib/api"
import type { StewardStatus } from "@/lib/contracts"

/**
 * The Steward window's control bar, shown above the private steward chat.
 *
 * It shows the seat and the agent behind @steward, and drives the steward:
 * Switch types the chat's own `switch to AGENT` command (one path, one owner
 * gate), Start takes the seat with the epoch the person types here and starts
 * it (no terminal: the person stays in the app), Stop asks for the handoff
 * note and stops it. Outcomes of the slow actions arrive as chat messages.
 * Closing this window changes nothing: the steward runs on its own.
 */
export function StewardPanel({ autoStart = false }: { autoStart?: boolean }) {
  const [status, setStatus] = useState<StewardStatus | null>(null)
  const [agent, setAgent] = useState("")
  const [confirm, setConfirm] = useState("")
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState("")
  const [error, setError] = useState("")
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
    setNote("")
    setError("")
    try {
      const message = await fn()
      setNote(message || `${label} requested`)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : String(err))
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
  const pending = status?.busy

  return (
    <section
      aria-label="Steward controls"
      className="flex shrink-0 flex-wrap items-center gap-2 border-b border-border/70 bg-muted/30 px-3 py-2 text-[12px] sm:px-5"
    >
      <span className="flex items-center gap-1.5">
        <span
          aria-hidden="true"
          className={`size-2 rounded-full ${running ? "bg-emerald-500" : "bg-zinc-400"}`}
        />
        <strong data-testid="steward-state">
          {running ? "Running" : status?.stopped_by_user ? "Stopped by you" : "Stopped"}
        </strong>
        {running && current && <span className="text-muted-foreground">on {current}</span>}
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
        title="The agentic tool and model behind @steward"
        value={agent}
      >
        {status?.agents.map((a) => (
          <option key={a.name} value={a.name}>
            {a.name}
            {a.tool ? ` (${a.tool}${a.band ? `, L${a.band}` : ""})` : ""}
            {a.current ? " · current" : ""}
          </option>
        ))}
      </select>

      {running ? (
        <>
          <Button
            disabled={busy || !agent || agent === current || !!pending}
            onClick={() => act("switch", () => postDM("steward", `switch to ${agent}`).then(() => ""))}
            size="sm"
            title="Hand over to the selected agent; the current one writes its handoff note first"
            variant="secondary"
          >
            <Repeat className="size-3.5" />
            Switch
          </Button>
          <Button
            disabled={busy || !!pending}
            onClick={() => act("stop", stopSteward)}
            size="sm"
            title="Ask the steward for its handoff note, then stop it and release the seat"
            variant="outline"
          >
            <Square className="size-3.5" />
            Stop
          </Button>
        </>
      ) : (
        <>
          <label className="text-muted-foreground" htmlFor="steward-confirm">
            Type {status?.epoch ?? "the epoch"} to take the seat
          </label>
          <input
            autoComplete="off"
            className="h-7 w-14 rounded-md border border-border bg-background px-2 text-[12px]"
            disabled={busy}
            id="steward-confirm"
            inputMode="numeric"
            onChange={(e) => setConfirm(e.target.value)}
            value={confirm}
          />
          <Button
            disabled={busy || confirm.trim() === ""}
            onClick={() =>
              act("start", async () => {
                const message = await startSteward(agent, confirm)
                setConfirm("")
                return message
              })
            }
            size="sm"
            title="Take the steward seat and start the steward on the selected agent"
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
        title="Refresh"
        variant="ghost"
      >
        <RefreshCw className="size-3.5" />
      </Button>

      {(note || error || status?.detail) && (
        <p
          className={`basis-full text-[11px] ${error ? "text-destructive" : "text-muted-foreground"}`}
          role={error ? "alert" : "status"}
        >
          {error || note || status?.detail}
        </p>
      )}
    </section>
  )
}
