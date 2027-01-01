import { useState, type FormEvent } from "react"
import { Plus } from "lucide-react"

import { AgentBadge } from "@/components/agent-badge"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { badgeAgentName, plainBadgeText } from "@/lib/board"
import type { AgentOption } from "@/lib/contracts"

interface NewRoomDialogProps {
  creating: boolean
  agents: AgentOption[]
  onCreate: (topic: string, owner: string, participants: string[]) => Promise<boolean>
  open?: boolean
  onOpenChange?: (open: boolean) => void
}

function agentOptionText(agent: AgentOption, includeTemporary: boolean): string {
  const parts = [
    agent.nick && agent.nick !== agent.name ? `${agent.nick} · ${agent.name}` : agent.name,
    agent.badge ? plainBadgeText(agent.badge) : "",
    includeTemporary && agent.ephemeral ? "temporary" : "",
    agent.available ? "" : "unavailable here",
  ]
  return parts.filter(Boolean).join(" · ")
}

/**
 * Opening a room is the one thing the browser could not do: every room had to
 * be started from the CLI, which left the web surface able to join a
 * conversation but never to begin one.
 *
 * Relay distinguishes a governed one-agent Chat from a Meet room. A meeting
 * may begin with one agent and grow, but it owns shared roster/outcome/minutes
 * semantics from creation; it is never stored as a Chat conversation.
 */
export function NewRoomDialog({ agents, creating, onCreate, open: controlledOpen, onOpenChange }: NewRoomDialogProps) {
  const [internalOpen, setInternalOpen] = useState(false)
  const open = controlledOpen ?? internalOpen
  const setOpen = onOpenChange ?? setInternalOpen
  const [topic, setTopic] = useState("")
  const [owner, setOwner] = useState("")
  const [participants, setParticipants] = useState<string[]>([])
  const ready = topic.trim().length > 0 && owner.length > 0 && participants.length > 0
  const selectedOwner = agents.find((agent) => agent.name === owner)
  const participantCandidates = agents.filter((agent) => agent.name !== owner)

  async function submit(event: FormEvent) {
    event.preventDefault()
    if (!ready || creating) return
    if (await onCreate(topic.trim(), owner, participants)) {
      setTopic("")
      setOwner("")
      setParticipants([])
      setOpen(false)
    }
    // On failure the dialog stays open with the input intact — the error is
    // rendered in the room view, and discarding what was typed would make a
    // transient failure cost the user their message.
  }

  return (
    <Dialog onOpenChange={setOpen} open={open}>
      <DialogTrigger asChild>
        <Button
          className="h-7 gap-1 px-2 text-[11px] text-sidebar-foreground/75 hover:text-sidebar-foreground"
          size="sm"
          variant="ghost"
        >
          <Plus className="size-3.5" /> New meeting
        </Button>
      </DialogTrigger>
      <DialogContent
        className="max-h-[85dvh] overflow-y-auto sm:max-w-[440px]"
        onEscapeKeyDown={(event) => {
          const card = document.getElementById("agent-card")
          if (card && !card.hidden) {
            event.preventDefault()
          }
        }}
        onInteractOutside={(event) => {
          const card = document.getElementById("agent-card")
          if (card && !card.hidden && event.target instanceof Node && card.contains(event.target)) {
            event.preventDefault()
          }
        }}
      >
        <form onSubmit={submit}>
          <DialogHeader>
            <DialogTitle>New meeting</DialogTitle>
            <DialogDescription>
              Meet is for a shared room with membership, roles, outcomes, and
              optional minutes. For a plain one-to-one conversation, use Chat.
            </DialogDescription>
          </DialogHeader>

          <div className="grid gap-4 py-5">
            <div className="grid gap-1.5">
              <label className="text-[13px] font-medium" htmlFor="room-topic">
                Topic
              </label>
              <Input
                autoFocus
                id="room-topic"
                onChange={(event) => setTopic(event.target.value)}
                placeholder="What is this room about?"
                value={topic}
              />
            </div>
            <div className="grid gap-1.5">
              <label className="text-[13px] font-medium" htmlFor="room-owner">
                Facilitator
              </label>
              <select
                className="h-9 rounded-md border border-input bg-transparent px-3 text-[12px] outline-none focus-visible:ring-2 focus-visible:ring-ring"
                id="room-owner"
                onChange={(event) => {
                  const next = event.currentTarget.value
                  setOwner(next)
                  setParticipants((current) => current.filter((name) => name !== next))
                }}
                value={owner}
              >
                <option value="">Choose a registered agent…</option>
                {agents.map((agent) => (
                  <option key={agent.name} value={agent.name}>
                    {agentOptionText(agent, false)}
                  </option>
                ))}
              </select>
              {selectedOwner?.badge && (
                <div
                  className="flex flex-wrap items-center gap-2 text-[12px]"
                  data-key={`new-room-owner:${selectedOwner.name}`}
                  data-testid="new-room-owner-badge"
                >
                  <span className="font-medium">
                    {badgeAgentName(selectedOwner.badge, selectedOwner.nick || selectedOwner.name)}
                  </span>
                  <AgentBadge badge={selectedOwner.badge} rowKey={`new-room-owner:${selectedOwner.name}`} />
                </div>
              )}
              <p className="text-[11px] text-muted-foreground">
                Required. Meet never chooses a facilitator for you.
              </p>
            </div>
            <div className="grid gap-1.5">
              <label className="text-[13px] font-medium" htmlFor="room-agents">
                Participants
              </label>
              <select
                className="min-h-32 rounded-md border border-input bg-transparent px-3 py-2 text-[12px] outline-none focus-visible:ring-2 focus-visible:ring-ring"
                id="room-agents"
                multiple
                onChange={(event) => setParticipants(Array.from(event.currentTarget.selectedOptions, (option) => option.value))}
                value={participants}
              >
                {participantCandidates.map((agent) => (
                  <option key={agent.name} value={agent.name}>
                    {agentOptionText(agent, true)}
                  </option>
                ))}
              </select>
              {participantCandidates.some((agent) => agent.badge) && (
                <div
                  className="max-h-36 space-y-1.5 overflow-y-auto rounded-md border border-border/70 p-2"
                  data-testid="new-room-agent-badges"
                >
                  {participantCandidates.map((agent) =>
                    agent.badge ? (
                      <div
                        className="flex flex-wrap items-center justify-between gap-2 text-[12px]"
                        data-agent={agent.name}
                        data-key={`new-room-agent:${agent.name}`}
                        key={agent.name}
                      >
                        <span className="min-w-0 truncate">
                          <span className="font-medium">
                            {agent.badge.name || agent.nick || agent.name}
                          </span>
                          {agent.badge.about && (
                            <span className="text-muted-foreground"> · {agent.badge.about}</span>
                          )}
                          {agent.ephemeral && (
                            <span className="text-muted-foreground"> · temporary</span>
                          )}
                          {!agent.available && (
                            <span className="text-muted-foreground"> · unavailable here</span>
                          )}
                        </span>
                        <AgentBadge badge={agent.badge} rowKey={`new-room-agent:${agent.name}`} />
                      </div>
                    ) : null,
                  )}
                </div>
              )}
              <p className="text-[11px] text-muted-foreground">
                Choose registered agents. Use Ctrl/⌘ to select several.
              </p>
            </div>
          </div>

          <DialogFooter>
            <Button
              onClick={() => setOpen(false)}
              type="button"
              variant="ghost"
            >
              Cancel
            </Button>
            <Button disabled={!ready || creating} type="submit">
              {creating ? "Opening…" : "Open meeting"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
