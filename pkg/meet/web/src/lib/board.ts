import { useEffect, useState } from "react"

import { usingMock } from "@/lib/api"
import type { AgentBadgeData } from "@/lib/contracts"

export type BoardRow = Record<string, unknown> & {
  holder?: string
  agent?: string
  tool?: string
  model?: string
  band?: string
  shape_auto?: string
  badge?: AgentBadgeData
}

export interface AgentBadgeOptions {
  still?: boolean
  word?: boolean
  short?: boolean
}

export interface BashyBoard {
  subscribe(callback: (board: unknown) => void): () => void
  rows(board: unknown, panel: string): BoardRow[]
  agentBadge?(badge: AgentBadgeData, opts?: AgentBadgeOptions): HTMLElement
  agentName?(badge?: AgentBadgeData, otherwise?: string): string
}

declare global {
  interface Window {
    bashyBoard?: BashyBoard
  }
}

let dashboardLoading: Promise<BashyBoard | null> | undefined
let widgetsLoading: Promise<BashyBoard> | undefined

function loadScript(src: string): Promise<boolean> {
  return new Promise((resolve) => {
    const script = document.createElement("script")
    script.src = src
    script.onload = () => resolve(true)
    script.onerror = () => {
      script.remove()
      resolve(false)
    }
    document.head.append(script)
  })
}

function dashboardCandidates(): string[] {
  const isStewardApp = new URLSearchParams(window.location.search).get("app") === "steward"
  const preferred = isStewardApp ? ["dashboard.js", "../dashboard.js"] : ["../dashboard.js", "dashboard.js"]
  const seen = new Set<string>()
  const out: string[] = []
  for (const rel of preferred) {
    const resolved = new URL(rel, document.baseURI).href
    if (!seen.has(resolved)) {
      seen.add(resolved)
      out.push(resolved)
    }
  }
  return out
}

/**
 * Load the console's shared dashboard.js once, without failing when Meet is
 * opened outside a host that serves it (e.g. demo mode or cloud relay).
 */
export function loadDashboard(): Promise<BashyBoard | null> {
  if (window.bashyBoard) return Promise.resolve(window.bashyBoard)
  if (usingMock) return Promise.resolve(null)
  dashboardLoading ??= (async () => {
    for (const src of dashboardCandidates()) {
      const ok = await loadScript(src)
      if (ok && window.bashyBoard) return window.bashyBoard
    }
    return window.bashyBoard ?? null
  })()
  return dashboardLoading
}

/**
 * Load the full set of shared Steward dashboard widgets, reusing the single
 * dashboard.js load so it never executes twice or resets subscribers.
 */
export function loadStewardWidgets(): Promise<BashyBoard> {
  widgetsLoading ??= (async () => {
    const css = document.createElement("link")
    css.rel = "stylesheet"
    css.href = "vendor/xterm.css"
    document.head.append(css)
    const feed = await loadDashboard()
    if (!feed) throw new Error("Dashboard unavailable")
    await Promise.all(
      ["vendor/xterm", "vendor/xterm-addon-fit", "stats", "sprint", "agents", "trip"].map(
        (name) =>
          new Promise<void>((resolve, reject) => {
            const script = document.createElement("script")
            script.src = name + ".js"
            script.onload = () => resolve()
            script.onerror = reject
            document.head.append(script)
          }),
      ),
    )
    return feed
  })()
  return widgetsLoading
}

export function useBashyBoard(): BashyBoard | null {
  const [board, setBoard] = useState<BashyBoard | null>(() => window.bashyBoard ?? null)
  useEffect(() => {
    if (board) return
    let active = true
    void loadDashboard().then((loaded) => {
      if (active && loaded) setBoard(loaded)
    })
    return () => {
      active = false
    }
  }, [board])
  return board
}

/** Plain-word fallback (A-186) when dashboard.js is not loaded or inside native <option> text. */
export function plainBadgeText(badge?: AgentBadgeData): string {
  if (!badge) return ""
  const level = badge.level > 0
    ? [badge.level_text, badge.how].filter(Boolean).join(" ")
    : badge.level_word
  return [badge.role_word, level].filter(Boolean).join(" · ")
}

export function badgeAgentName(badge?: AgentBadgeData, otherwise = ""): string {
  if (!badge) return otherwise
  return (
    window.bashyBoard?.agentName?.(badge, otherwise) ??
    ([badge.name, badge.about].filter(Boolean).join(" · ") || otherwise)
  )
}
