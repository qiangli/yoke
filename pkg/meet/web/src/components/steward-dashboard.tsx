import { createElement, useEffect, useState } from "react"

import { AgentBadge } from "@/components/agent-badge"
import { badgeAgentName, loadStewardWidgets, type BoardRow } from "@/lib/board"

export function StewardDashboard({ onSeat }: { onSeat: (seat?: BoardRow) => void }) {
  const [gear, setGear] = useState<BoardRow>()
  const [ready, setReady] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  useEffect(() => {
    let active = true
    let unsubscribe: (() => void) | undefined
    const unavailable = () => setError("Dashboard unavailable · bashy meet serve")
    document.addEventListener("bashy-board-unavailable", unavailable)
    loadStewardWidgets().then(feed => {
      if (!active) return
      setReady(true)
      unsubscribe = feed.subscribe(board => {
        const seat = feed.rows(board, "steward")[0]
        setGear(seat)
        onSeat(seat)
        setError("")
      })
    }).catch(unavailable)
    return () => {
      active = false
      unsubscribe?.()
      document.removeEventListener("bashy-board-unavailable", unavailable)
    }
  }, [onSeat])
  const auto = gear?.shape_auto === "true"
  const fallbackLabel = [
    gear?.holder,
    gear?.agent !== gear?.holder && gear?.agent,
    gear?.tool,
    gear?.model,
  ].filter(Boolean).join(" · ")
  const gearLabel = badgeAgentName(gear?.badge, fallbackLabel)
  const change = async () => {
    setBusy(true)
    try {
      const response = await fetch("api/shape/auto", {
        method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({enabled: !auto}),
      })
      const result = await response.json()
      if (!response.ok) throw new Error(result.error)
      setGear({...gear, shape_auto: String(result.enabled)})
      setError("")
    } catch (err) {
      setError(String(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <section aria-label="Steward dashboard" className="mx-auto grid max-w-6xl gap-4 px-3 py-3 text-sm sm:px-5">
      <div className="flex flex-wrap items-center gap-2 text-xs" data-testid="steward-gear-line">
        {(gearLabel || gear?.badge) && (
          <span className="inline-flex flex-wrap items-center gap-2" data-key="steward-gear">
            {gearLabel && <strong>{gearLabel}</strong>}
            <AgentBadge badge={gear?.badge} rowKey="steward-gear" />
          </span>
        )}
        <code className="text-muted-foreground">bashy steward start | stop | release</code>
        <button className="ml-auto rounded-md border bg-card px-3 py-2 disabled:opacity-50" disabled={busy || !gear?.shape_auto}
          role="switch" aria-checked={auto} onClick={change}>
          Shape auto {gear ? (auto ? "on" : "off") : "…"} · <code>bashy shape auto {auto ? "off" : "on"}</code>
        </button>
      </div>
      {error && <p role="alert">{error}</p>}
      {ready ? <>
        {createElement("bashy-stats")}
        {createElement("bashy-trip")}
        {createElement("bashy-sprint")}
        <h2 className="font-semibold">Sessions</h2>
        {createElement("bashy-agents", {dock: ""})}
      </> : !error && <p role="status">Reading the board…</p>}
      <code className="text-xs text-muted-foreground">bashy steward dashboard --json --expand work,sessions,quota</code>
    </section>
  )
}
