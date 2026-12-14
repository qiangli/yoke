import { useEffect, useRef, useState } from "react"
import { LoaderCircle, Mic, Square } from "lucide-react"

import { Button } from "@/components/ui/button"

const endpoint = "api/voice/transcribe"
const maxBytes = 8 * 1024 * 1024
const formats = ["audio/webm;codecs=opus", "audio/webm", "audio/mp4", "audio/ogg;codecs=opus"]

type VoiceProps = {
  disabled: boolean
  onDraft: (text: string) => void
}

export function Voice({ disabled, onDraft }: VoiceProps) {
  const [fix, setFix] = useState("Checking local transcription…")
  const [phase, setPhase] = useState<"idle" | "asking" | "recording" | "transcribing">("idle")
  const [error, setError] = useState("")
  const recorder = useRef<MediaRecorder | null>(null)
  const lifetime = useRef<AbortController | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    lifetime.current = controller
    const { signal } = controller
    void fetch(endpoint, { signal, mode: "same-origin", cache: "no-store" })
      .then(response => response.json())
      .then(status => {
        if (signal.aborted) return
        if (!status.available) setFix(status.fix || status.error || "Local transcription unavailable.")
        else if (!navigator.mediaDevices?.getUserMedia || typeof MediaRecorder === "undefined")
          setFix("Use a browser with microphone access on HTTPS or localhost.")
        else setFix("")
      })
      .catch(() => {
        if (!signal.aborted) setFix("Cannot reach local transcription. Reload to retry.")
      })
    return () => {
      controller.abort()
      recorder.current?.stream.getTracks().forEach(track => track.stop())
    }
  }, [])

  async function start() {
    const signal = lifetime.current?.signal
    if (!signal || signal.aborted) return
    setError("")
    setPhase("asking")
    let stream: MediaStream | undefined
    const release = () => stream?.getTracks().forEach(track => track.stop())
    try {
      stream = await navigator.mediaDevices.getUserMedia({ audio: true })
      if (signal.aborted) return release()
      const mimeType = typeof MediaRecorder.isTypeSupported === "function"
        ? formats.find(type => MediaRecorder.isTypeSupported(type))
        : "audio/webm"
      if (!mimeType) throw new Error("Unsupported recording format")
      const mic = new MediaRecorder(stream, { mimeType })
      recorder.current = mic
      const chunks: Blob[] = []
      let size = 0
      let failed = false
      mic.onerror = () => { failed = true }
      mic.ondataavailable = ({ data }) => {
        size += data.size
        if (size <= maxBytes) chunks.push(data)
        else if (mic.state === "recording") mic.stop()
      }
      mic.onstop = async () => {
        release()
        recorder.current = null
        if (signal.aborted) return
        setPhase("transcribing")
        try {
          if (failed || !size) throw new Error("No audio recorded. Try again.")
          if (size > maxBytes) throw new Error("Recording exceeds 8 MiB. Try a shorter message.")
          const response = await fetch(endpoint, {
            method: "POST", mode: "same-origin", redirect: "error", signal,
            body: new Blob(chunks, { type: mic.mimeType || mimeType }),
          })
          const result = await response.json()
          if (!response.ok || result.error) throw new Error(result.error || "Local transcription failed.")
          if (!result.text?.trim()) throw new Error("No speech detected. Try again.")
          if (!signal.aborted) onDraft(result.text.trim())
        } catch (err) {
          if (!signal.aborted) setError(err instanceof Error ? err.message : "Local transcription failed.")
        } finally {
          if (!signal.aborted) setPhase("idle")
        }
      }
      mic.start(1000)
      setPhase("recording")
    } catch {
      release()
      recorder.current = null
      if (!signal.aborted) {
        setError("Cannot record. Check microphone access and browser support.")
        setPhase("idle")
      }
    }
  }

  const recording = phase === "recording"
  const busy = phase === "asking" || phase === "transcribing"
  const label = recording ? "Stop recording" : "Speak to type"
  return (
    <div className="flex min-w-0 items-center gap-2 px-2.5 pb-2 text-[11px] text-muted-foreground">
      <Button
        type="button"
        data-testid="voice-button"
        aria-label={label}
        title={label}
        disabled={busy || (!recording && (disabled || !!fix))}
        onClick={() => {
          const mic = recorder.current
          if (mic?.state === "recording") mic.stop()
          else if (!mic) void start()
        }}
        size="sm"
        variant={recording ? "destructive" : "outline"}
      >
        {busy ? <LoaderCircle className="animate-spin" /> : recording ? <Square /> : <Mic />}
        {label}
      </Button>
      <span role="status" className="min-w-0 break-words">
        {fix ? <code>{fix}</code> : error || (
          phase === "asking" ? "Allow microphone access to begin."
          : recording ? "Recording locally…"
          : phase === "transcribing" ? "Transcribing locally…"
          : "Review the draft before sending."
        )}
        {!fix && <code className="ml-1">bashy transcribe FILE</code>}
      </span>
    </div>
  )
}
