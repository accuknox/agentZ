"use client"

import { AnimatePresence, motion, useReducedMotion } from "motion/react"
import { useContext, useEffect, useRef, useState } from "react"
import { RefreshCw } from "lucide-react"
import { AgentAppearanceContext, AgentPresence } from "@/components/interior/agent-presence"
import { defaultAgentAppearance, mascots } from "@/data/mascots"
import { StateIllustration } from "@/components/state-illustration"
import { Button } from "@/components/ui/button"
import type { AgentReadiness } from "@/components/agent-readiness"
import { cn } from "@/lib/utils"
import styles from "./agent-wake.module.css"

const enter = [0.16, 1, 0.3, 1] as const
const exit = [0.3, 0, 1, 1] as const

/** wakePhase is the public line for a wake; it never names infrastructure. */
function wakePhase(readiness: AgentReadiness) {
  if (readiness.kind === "asleep") return "Waking it up…"
  if (readiness.kind === "waking" && readiness.stage !== "STARTING")
    return "This usually takes less than a minute."
  if (readiness.kind === "waking" || readiness.kind === "starting") return "Almost there…"
  return undefined
}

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
  return seconds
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
function useDwell(value: string | undefined) {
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
function FadeLine({ text, className }: { text: string | undefined; className?: string }) {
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
          {text ?? " "}
        </motion.span>
      </AnimatePresence>
    </span>
  )
}

// Accents sit on the mascot's head, which each breed carries in a different place.
function useHead() {
  const appearance = useContext(AgentAppearanceContext) ?? defaultAgentAppearance
  const [x, y, x2, y2] = mascots[appearance.breed].eyes
  return {
    x: ((x + x2) / 2 / 124) * 100,
    right: ((x2 + 8) / 124) * 100,
    top: (Math.min(y, y2) / 128) * 100,
  }
}

/** Accent drifts z's off a sleeping mascot or circles stars over a dazed one. */
function Accent({ kind }: { kind: "snooze" | "dizzy" | undefined }) {
  const head = useHead()
  const style =
    kind === "dizzy"
      ? { left: `${head.x}%`, top: `${head.top - 15}%` }
      : { left: `${head.right}%`, top: `${head.top + 2}%` }
  return (
    <AnimatePresence initial={false}>
      {kind ? (
        <motion.span
          key={kind}
          className={kind === "dizzy" ? styles.dizzy : styles.snooze}
          style={style}
          aria-hidden="true"
          initial={{ opacity: 0 }}
          animate={{ opacity: 1, transition: { duration: 0.2, ease: enter } }}
          exit={{ opacity: 0, transition: { duration: 0.3, ease: exit } }}
        >
          {kind === "dizzy" ? (
            <>
              <Sparkle />
              <Sparkle />
              <Sparkle />
            </>
          ) : (
            <>
              <span>z</span>
              <span>z</span>
              <span>z</span>
            </>
          )}
        </motion.span>
      ) : null}
    </AnimatePresence>
  )
}

function Sparkle() {
  return (
    <svg viewBox="0 0 10 10">
      <path d="M5 0q.6 4.4 5 5q-4.4 .6 -5 5q-.6 -4.4 -5 -5q4.4 -.6 5 -5z" />
    </svg>
  )
}

function RetryButton({ retrying, onRetry }: { retrying: boolean; onRetry: () => void }) {
  return (
    <Button disabled={retrying} onClick={onRetry} size="sm" type="button" variant="outline">
      <RefreshCw
        data-icon="inline-start"
        aria-hidden="true"
        className={retrying ? "motion-safe:animate-spin" : undefined}
      />
      {retrying ? "Trying again…" : "Try again"}
    </Button>
  )
}

function wakeTitle(name: string, readiness: AgentReadiness) {
  switch (readiness.kind) {
    case "asleep":
      return `${name} is asleep`
    case "starting":
      return `${name} is getting ready`
    case "failed":
      return `${name} couldn't wake up`
    case "ready":
    case "unknown":
      return `${name} is awake`
    default:
      return `${name} is waking up`
  }
}

function useWakeClock(readiness: AgentReadiness, active: boolean) {
  const waiting = readiness.kind === "waking" || readiness.kind === "starting"
  return useElapsed(waiting ? readiness.since : undefined, waiting && active)
}

/**
 * AgentWake fills the transcript while a conversation can't be shown yet. The
 * mascot carries the wait; the words stay plain and never name internals.
 */
export function AgentWake({
  name,
  readiness,
  opening,
  retrying,
  onRetry,
}: {
  name: string
  readiness: AgentReadiness
  opening: boolean
  retrying: boolean
  onRetry: () => void
}) {
  const reduced = useReducedMotion()
  const failed = readiness.kind === "failed"
  const seconds = useWakeClock(readiness, !opening)
  const slow = !failed && !opening && seconds >= 90
  const presence = presenceOf(readiness)
  const title = wakeTitle(name, readiness)
  let line = opening ? "Opening your chat…" : wakePhase(readiness)
  if (failed) line = "Something went wrong while waking it. Give it another try."
  if (slow) line = "Taking a little longer than usual."
  const shown = useDwell(line) ?? line
  return (
    <div className="flex h-full w-full items-center justify-center px-4">
      <div className="flex w-full max-w-sm flex-col items-center text-center">
        <motion.div
          initial={reduced ? false : { opacity: 0, y: 4 }}
          animate={{ opacity: 1, y: 0 }}
          transition={{ duration: 0.24, ease: enter }}
        >
          <StateIllustration badge={failed ? "!" : null}>
            <span className="relative">
              <AgentPresence state={presence} size={88} />
              <Accent
                kind={
                  presence === "unwell"
                    ? "dizzy"
                    : presence === "asleep" || presence === "waking"
                      ? "snooze"
                      : undefined
                }
              />
            </span>
          </StateIllustration>
        </motion.div>
        <h2 className="text-lg font-semibold tracking-tight text-balance">{title}</h2>
        <p role="status" aria-live="polite" className="sr-only">
          {`${title}. ${line ?? ""}`}
        </p>
        <FadeLine text={shown} className="mt-1 max-w-full text-sm text-muted-foreground" />
        <div className="mt-3 flex min-h-9 items-center justify-center text-xs text-muted-foreground">
          {failed ? (
            <RetryButton retrying={retrying} onRetry={onRetry} />
          ) : !opening && seconds >= 8 ? (
            <span className="tabular-nums" aria-hidden="true">
              {formatElapsed(seconds)}
            </span>
          ) : null}
        </div>
      </div>
    </div>
  )
}

function statusLine(name: string, readiness: AgentReadiness, slow: boolean) {
  if (readiness.kind === "asleep") return `${name} went to sleep. Send a message to wake it up.`
  if (readiness.kind === "failed") return `${name} couldn't wake up.`
  if (slow) return `${name} is taking a little longer than usual…`
  if (readiness.kind === "starting") return `${name} is getting ready…`
  if (readiness.kind === "waking" && readiness.stage === "STARTING")
    return `${name} is almost ready…`
  return `${name} is waking up…`
}

/**
 * AgentStatusRow sits where the Agent's activity appears at the end of a
 * transcript that stays readable while the Agent sleeps, wakes or fails.
 */
export function AgentStatusRow({
  name,
  readiness,
  retrying,
  onRetry,
  className,
}: {
  name: string
  readiness: AgentReadiness
  retrying: boolean
  onRetry: () => void
  className?: string
}) {
  const reduced = useReducedMotion()
  const seconds = useWakeClock(readiness, true)
  const target = statusLine(name, readiness, seconds >= 90)
  const text = useDwell(target) ?? target
  return (
    <motion.div
      initial={reduced ? false : { opacity: 0 }}
      animate={{ opacity: 1 }}
      transition={{ duration: 0.15, ease: enter }}
      className={cn("flex min-h-12 items-center gap-2", className)}
    >
      <AgentPresence state={presenceOf(readiness)} size={44} />
      <p role="status" aria-live="polite" className="sr-only">
        {target}
      </p>
      <FadeLine text={text} className="min-w-0 text-sm text-muted-foreground" />
      {seconds >= 8 ? (
        <span className="shrink-0 text-xs text-muted-foreground tabular-nums" aria-hidden="true">
          {formatElapsed(seconds)}
        </span>
      ) : null}
      {readiness.kind === "failed" ? <RetryButton retrying={retrying} onRetry={onRetry} /> : null}
    </motion.div>
  )
}

/**
 * WakeSendLabel sits beside Send while a first message waits for the Agent,
 * and pulses once when Enter is pressed too early.
 */
export function WakeSendLabel({
  readiness,
  nudge,
  clock,
}: {
  readiness: AgentReadiness
  nudge: number
  clock: boolean
}) {
  const reduced = useReducedMotion()
  const since =
    readiness.kind === "waking" || readiness.kind === "starting" ? readiness.since : undefined
  const seconds = useElapsed(since, clock)
  const ref = useRef<HTMLSpanElement>(null)
  useEffect(() => {
    if (!nudge || reduced) return
    ref.current?.animate([{ opacity: 1 }, { opacity: 0.45, offset: 0.35 }, { opacity: 1 }], {
      duration: 240,
      easing: "cubic-bezier(.16,1,.3,1)",
    })
  }, [nudge, reduced])
  return (
    <span
      ref={ref}
      className="text-xs whitespace-nowrap text-muted-foreground tabular-nums"
      aria-hidden="true"
    >
      Waking…{clock && seconds >= 8 ? ` ${formatElapsed(seconds)}` : ""}
    </span>
  )
}
