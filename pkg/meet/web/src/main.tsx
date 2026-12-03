import { StrictMode } from "react"
import { createRoot } from "react-dom/client"

import { App } from "./App"
import { StewardApp } from "./StewardApp"
import "./index.css"

// ?app=steward is the Steward app: only the private chat with the steward.
// Pin the conversation before the room hook reads the URL.
const params = new URLSearchParams(window.location.search)
const stewardApp = params.get("app") === "steward"
if (stewardApp && params.get("dm") !== "steward") {
  const next = new URL(window.location.href)
  next.searchParams.delete("room")
  next.searchParams.set("dm", "steward")
  window.history.replaceState(null, "", next)
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>{stewardApp ? <StewardApp /> : <App />}</StrictMode>,
)
