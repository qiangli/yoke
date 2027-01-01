import { useEffect, useRef } from "react"

import { plainBadgeText, useBashyBoard } from "@/lib/board"
import type { AgentBadgeData } from "@/lib/contracts"

interface AgentBadgeProps {
  badge?: AgentBadgeData
  still?: boolean
  word?: boolean
  short?: boolean
  rowKey?: string
  className?: string
}

/**
 * Renders the shared role and level mark from dashboard.js (`window.bashyBoard.agentBadge`).
 * Falls back to plain words (A-186) when dashboard.js is not loaded.
 * Updates DOM only when the serialized badge changes so open tooltip cards stay open across polls.
 */
export function AgentBadge({
  badge,
  still = false,
  word = true,
  short = false,
  rowKey,
  className,
}: AgentBadgeProps) {
  const board = useBashyBoard()
  const hostRef = useRef<HTMLSpanElement>(null)
  const serialized = badge ? JSON.stringify(badge) : ""
  const draw = board?.agentBadge

  useEffect(() => {
    const host = hostRef.current
    if (!host || !draw || !serialized) return
    const parsed = JSON.parse(serialized) as AgentBadgeData
    host.replaceChildren(draw(parsed, { still, word, short }))
  }, [draw, serialized, still, word, short])

  if (!badge) return null
  if (draw) {
    return <span key="board" className={className} data-key={rowKey} ref={hostRef} />
  }
  return (
    <span key="plain" className={className ?? "text-[11px] text-muted-foreground"} data-key={rowKey}>
      {plainBadgeText(badge)}
    </span>
  )
}
