"use client"

import { AnimatePresence, motion, useReducedMotion } from "motion/react"
import { useEffect, useRef, useState } from "react"
import { AgentPresence } from "@/components/interior/agent-presence"
import { WakeButton, type AgentReadiness } from "@/components/agent-readiness"
import { cn } from "@/lib/utils"

const enter = [0.16, 1, 0.3, 1] as const
const exit = [0.3, 0, 1, 1] as const

/**
 * useElapsed counts seconds since a wake began. It ticks only while the page
 * is visible, every second at first and every five seconds after 90.
 */
function useElapsed(since: number | undefined, active: boolean) {
  const [now, setNow] = useState(() => Date.now())
  const [start] = useState(() => Date.now())
  const origin = since ?? start
  const seconds = Math.max(0, Math.floor((now - origin) / 1000))
  const slow = seconds >= 90
  useEffect(() => {
    let timer: ReturnType<typeof setInterval> | undefined
    const sync = () => {
      clearInterval(timer)
      if (!active || document.hidden) return
      setNow(Date.now())
      timer = setInterval(() => setNow(Date.now()), slow ? 5000 : 1000)
    }
    sync()
    document.addEventListener("visibilitychange", sync)
    return () => {
      clearInterval(timer)
      document.removeEventListener("visibilitychange", sync)
    }
  }, [active, slow])
  return active ? seconds : 0
}

function formatElapsed(seconds: number) {
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`
}

type Presence = "asleep" | "waking" | "starting" | "unwell" | "idle"

function presenceOf(readiness: AgentReadiness): Presence {
  if (readiness.kind === "asleep") return "asleep"
  if (readiness.kind === "waking" && readiness.stage !== "STARTING") return "waking"
  if (readiness.kind === "failed") return "unwell"
  if (readiness.kind === "ready" || readiness.kind === "unknown") return "idle"
  return "starting"
}

// A phase holds long enough to read, so a quick wake never flickers through it.
function useDwell(value: string) {
  const [shown, setShown] = useState(value)
  const [shownAt, setShownAt] = useState(0)
  useEffect(() => {
    if (value === shown) return
    const timer = setTimeout(
      () => {
        setShown(value)
        setShownAt(Date.now())
      },
      Math.max(0, shownAt + 800 - Date.now())
    )
    return () => clearTimeout(timer)
  }, [shown, shownAt, value])
  return shown
}

/** One line of text whose changes crossfade in place without moving layout. */
function FadeLine({ text, className }: { text: string; className?: string }) {
  const reduced = useReducedMotion()
  return (
    <span className={cn("grid", className)} aria-hidden="true">
      <AnimatePresence initial={false}>
        <motion.span
          key={text}
          className="col-start-1 row-start-1 truncate"
          initial={{ opacity: 0 }}
          animate={{ opacity: 1, transition: { duration: reduced ? 0 : 0.12, ease: enter } }}
          exit={{ opacity: 0, transition: { duration: reduced ? 0 : 0.08, ease: exit } }}
        >
          {text}
        </motion.span>
      </AnimatePresence>
    </span>
  )
}

function statusLine(name: string, readiness: AgentReadiness, slow: boolean, typingWakes: boolean) {
  // A ready Agent's row only lingers while its conversation loads.
  if (readiness.kind === "ready" || readiness.kind === "unknown") return "Opening your chat..."
  if (readiness.kind === "asleep")
    return typingWakes ? `${name} is asleep. Start typing to wake it up.` : `${name} is asleep.`
  if (readiness.kind === "failed") return `${name} couldn't wake up.`
  if (slow) return `${name} is taking a little longer than usual...`
  if (readiness.kind === "starting") return `${name} is getting ready...`
  if (readiness.kind === "waking" && readiness.stage === "STARTING")
    return `${name} is almost ready...`
  return `${name} is waking up...`
}

/**
 * AgentStatusRow is the one line above the composer that says why an Agent
 * can't answer yet. It pulses once when Enter is pressed too early. Without
 * onWake, typing is how a sleeping Agent wakes.
 */
export function AgentStatusRow({
  name,
  readiness,
  retrying,
  onRetry,
  onWake,
  nudge = 0,
  className,
}: {
  name: string
  readiness: AgentReadiness
  retrying: boolean
  onRetry: () => void
  onWake?: () => void
  nudge?: number
  className?: string
}) {
  const reduced = useReducedMotion()
  const waiting = readiness.kind === "waking" || readiness.kind === "starting"
  const seconds = useElapsed(waiting ? readiness.since : undefined, waiting)
  const target = statusLine(name, readiness, seconds >= 90, !onWake)
  const text = useDwell(target)
  const ref = useRef<HTMLDivElement>(null)
  const nudged = useRef(nudge)
  useEffect(() => {
    if (nudge === nudged.current || reduced) return
    nudged.current = nudge
    ref.current?.animate([{ opacity: 1 }, { opacity: 0.45, offset: 0.35 }, { opacity: 1 }], {
      duration: 240,
      easing: "cubic-bezier(.16,1,.3,1)",
    })
  }, [nudge, reduced])
  return (
    <motion.div
      ref={ref}
      initial={reduced ? false : { opacity: 0 }}
      animate={{ opacity: 1 }}
      transition={{ duration: 0.15, ease: enter }}
      className={cn("flex min-h-7 items-center gap-2 px-1", className)}
    >
      <AgentPresence state={presenceOf(readiness)} size={20} />
      <p role="status" aria-live="polite" className="sr-only">
        {target}
      </p>
      <FadeLine text={text} className="min-w-0 text-sm text-muted-foreground" />
      {seconds >= 8 ? (
        <span className="shrink-0 text-xs text-muted-foreground/70 tabular-nums" aria-hidden="true">
          {formatElapsed(seconds)}
        </span>
      ) : null}
      {readiness.kind === "failed" ? <WakeButton pending={retrying} onClick={onRetry} /> : null}
      {readiness.kind === "asleep" && onWake ? (
        <WakeButton pending={retrying} onClick={onWake} agentName={name} />
      ) : null}
    </motion.div>
  )
}
