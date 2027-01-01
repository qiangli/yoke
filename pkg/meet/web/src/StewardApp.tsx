import { useEffect, useState } from "react"

import { Composer } from "@/components/composer"
import { MessageList } from "@/components/message-list"
import { StewardDashboard } from "@/components/steward-dashboard"
import { StewardPanel } from "@/components/steward-panel"
import { TooltipProvider } from "@/components/ui/tooltip"
import { useMeetRoom } from "@/hooks/use-meet-room"
import type { BoardRow } from "@/lib/board"

/**
 * The Steward app: the person's assistant on this machine.
 *
 * Below the dashboard, the private chat with @steward, with the
 * controls that show who is behind it and let the person switch, start or
 * stop it. No room list, no other chats. It is the same meet server and the
 * same chat as the full Meet page (`?dm=steward`), so the history is one.
 * Opened from the tray's Steward item at `?app=steward`; main.tsx pins the
 * conversation to the steward before this renders.
 */
export function StewardApp() {
  const meet = useMeetRoom()
  const [session, setSession] = useState("")
  const [seat, setSeat] = useState<BoardRow>()
  const [unread, setUnread] = useState<number>()
  const [steering, setSteering] = useState(false)
  const [failure, setFailure] = useState<string | null>(null)
  const answering = [seat?.holder, seat?.agent !== seat?.holder && seat?.agent, seat?.tool, seat?.model].filter(Boolean).join(" · ")

  async function steer(text: string) {
    const drawer = document.querySelector<HTMLElement & { steer(text: string): Promise<unknown>, selected?: { id: string } }>("bashy-agents")
    if (!drawer || drawer.selected?.id !== session) {
      setFailure("Session changed. Reopen the console before steering.")
      return
    }
    setSteering(true)
    setFailure(null)
    try {
      await drawer.steer(text)
    } catch (err) {
      setFailure(String(err))
    } finally {
      setSteering(false)
    }
  }

  useEffect(() => {
    document.title = "Steward"
    const select = (event: Event) => {
      setFailure(null)
      setSession((event as CustomEvent<{id: string}>).detail.id)
    }
    const refresh = async () => {
      try {
        const res = await fetch("api/inbox?summary=1")
        setUnread(res.ok ? (await res.json()).viewer_unread : undefined)
      } catch {
        setUnread(undefined)
      }
    }
    void refresh()
    const timer = window.setInterval(refresh, 15000)
    window.addEventListener("bashy-session", select)
    return () => {
      window.clearInterval(timer)
      window.removeEventListener("bashy-session", select)
    }
  }, [])

  return (
    <TooltipProvider>
      <div className="flex h-dvh min-h-[420px] flex-col overflow-hidden bg-background text-foreground">
        <header className="console-bar shrink-0">
          <span className="console-brand" title="Steward — your assistant on this machine">
            <StewardLogo />
            <span className="console-wordmark flex">
              <b>Steward</b>
            </span>
          </span>
          <span className="flex-1" />
          <span className="hidden text-[11px] text-muted-foreground sm:inline">
            your assistant on this machine
          </span>
        </header>

        <div className="min-h-0 flex-[2] overflow-y-auto border-b border-border">
          <StewardPanel autoStart />
          <StewardDashboard onSeat={setSeat} />
        </div>

        <main className="flex min-h-[min(320px,60dvh)] min-w-0 flex-1 flex-col overflow-y-auto">
          <MessageList
            debugRaw={false}
            events={meet.events}
            kind="dm"
            live={meet.live}
            state={meet.state}
          />
          <div className="flex shrink-0 flex-wrap justify-between gap-x-3 border-t border-border bg-muted/30 px-4 py-1.5 text-xs" data-testid="chat-target">
            <strong>{session ? "Steering " + session : "Steward · " + (answering || "Awaiting seat")}</strong>
            <span>Inbox · {unread ?? "—"} unread</span>
            <code>{session ? "bashy chat steer " + session : "bashy meet dm steward"}</code>
            {!session && meet.error && <span>Start Meet with <code>bashy meet serve</code></span>}
          </div>
          <Composer
            key={session || "steward"}
            voice
            steerTo={session}
            error={session ? failure : meet.error}
            initialDraft={session ? "" : meet.draft}
            onDismissQueued={meet.dismissQueued}
            onRecipientChange={meet.setRecipient}
            onSend={session ? steer : meet.send}
            queued={session ? null : meet.queued}
            recipient={meet.recipient}
            sending={session ? steering : meet.sending}
            state={meet.state}
            kind="dm"
          />
        </main>
      </div>
    </TooltipProvider>
  )
}

/** The Steward's own mark: a concierge bell, so it never reads as Meet's chat bubble. */
function StewardLogo() {
  return (
    <svg aria-hidden="true" className="console-logo" viewBox="0 0 40 40">
      <rect fill="var(--logo-bg)" height="40" rx="10" width="40" />
      <path
        d="M9 27h22M11 27a9 9 0 0 1 18 0"
        fill="none"
        stroke="var(--logo-fg)"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth="2.5"
      />
      <path d="M20 15v-3M17 12h6" stroke="var(--logo-accent)" strokeLinecap="round" strokeWidth="2.5" />
      <path d="M8 31h24" stroke="var(--logo-fg)" strokeLinecap="round" strokeWidth="2.5" />
    </svg>
  )
}
