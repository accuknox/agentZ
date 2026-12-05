"use client"

import { AnimatePresence, motion, useReducedMotion } from "motion/react"
import { useEffect, useRef, useState } from "react"
import { AgentPresence } from "@/components/interior/agent-presence"
import { LoadingButton } from "@/components/interior/loading-button"
import {
  formatElapsed,
  useElapsed,
  wakePhase,
  type AgentReadiness,
} from "@/components/agent-readiness"
import { cn } from "@/lib/utils"

const enter = [0.16, 1, 0.3, 1] as const
const exit = [0.3, 0, 1, 1] as const

type Presence = "asleep" | "waking" | "starting" | "idle"

function presenceOf(readiness: AgentReadiness): Presence {
  if (readiness.kind === "asleep") return "asleep"
  if (readiness.kind === "waking" && readiness.stage !== "STARTING") return "waking"
  if (readiness.kind === "ready" || readiness.kind === "unknown") return "idle"
  return "starting"
}

// A phase holds long enough to read, so a quick wake never flickers through it.
function useDwell(value: string | undefined, ms = 800) {
  const [shown, setShown] = useState(value)
  const [shownAt, setShownAt] = useState(0)
  useEffect(() => {
    if (value === shown) return
    const timer = setTimeout(
      () => {
        setShown(value)
        setShownAt(Date.now())
      },
      Math.max(0, shownAt + ms - Date.now())
    )
    return () => clearTimeout(timer)
  }, [ms, shown, shownAt, value])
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
          {text ?? " "}
        </motion.span>
      </AnimatePresence>
    </span>
  )
}

function useWakeText(name: string, readiness: AgentReadiness, opening: boolean) {
  const target = opening ? "Opening your chat…" : wakePhase(readiness)
  const phase = useDwell(target) ?? target
  const waiting = readiness.kind === "waking" || readiness.kind === "starting"
  const seconds = useElapsed(waiting ? readiness.since : undefined, waiting && !opening)
  let title = `Waking ${name}`
  if (readiness.kind === "starting") title = `Getting ${name} ready`
  if (readiness.kind === "failed") title = `${name} couldn't wake up`
  return { title, phase: readiness.kind === "failed" ? undefined : phase, seconds }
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
  const { title, phase, seconds } = useWakeText(name, readiness, opening)
  const failed = readiness.kind === "failed"
  const slow = !failed && !opening && seconds >= 90
  return (
    <div className="flex h-full w-full items-center justify-center px-4">
      <div className="flex w-full max-w-[22rem] flex-col items-center text-center">
        <motion.div
          initial={reduced ? false : { opacity: 0.65 }}
          animate={{ opacity: 1 }}
          transition={{ duration: 0.15, ease: enter }}
        >
          <AgentPresence state={opening ? "idle" : presenceOf(readiness)} size={56} />
        </motion.div>
        <h2 className="mt-3 text-lg font-semibold text-balance">{title}</h2>
        <p role="status" aria-live="polite" className="sr-only">
          {failed ? `${title}.` : `${title}. ${phase ?? ""}`}
        </p>
        <FadeLine text={phase} className="mt-1 text-sm text-muted-foreground" />
        <div className="mt-2 flex min-h-10 flex-col items-center gap-0.5 text-xs text-muted-foreground">
          {failed ? (
            <LoadingButton
              className="mt-1"
              size="sm"
              variant="outline"
              pending={retrying}
              pendingLabel="Trying…"
              onClick={onRetry}
            >
              Try again
            </LoadingButton>
          ) : (
            <>
              {slow ? (
                <motion.span
                  initial={reduced ? false : { opacity: 0 }}
                  animate={{ opacity: 1 }}
                  transition={{ duration: 0.15, ease: enter }}
                >
                  Taking longer than usual.
                </motion.span>
              ) : null}
              {!opening && seconds >= 8 ? (
                <span className="tabular-nums" aria-hidden="true">
                  {formatElapsed(seconds)}
                </span>
              ) : null}
            </>
          )}
        </div>
      </div>
    </div>
  )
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
  const { title, phase, seconds } = useWakeText(name, readiness, false)
  const asleep = readiness.kind === "asleep"
  const failed = readiness.kind === "failed"
  let text = phase ? `${title} · ${phase}` : title
  if (asleep) text = `${name} went to sleep. Your next message wakes it.`
  if (failed) text = `${title}.`
  if (!failed && !asleep && seconds >= 90) text = `${title} · Taking longer than usual`
  return (
    <motion.div
      initial={reduced ? false : { opacity: 0 }}
      animate={{ opacity: 1 }}
      transition={{ duration: 0.15, ease: enter }}
      className={cn("flex min-h-12 items-center gap-2", className)}
    >
      <AgentPresence state={presenceOf(readiness)} size={44} />
      <p role="status" aria-live="polite" className="sr-only">
        {text}
      </p>
      <FadeLine text={text} className="min-w-0 text-sm text-muted-foreground" />
      {!asleep && !failed && seconds >= 8 ? (
        <span className="shrink-0 text-xs text-muted-foreground tabular-nums" aria-hidden="true">
          {formatElapsed(seconds)}
        </span>
      ) : null}
      {failed ? (
        <LoadingButton
          size="sm"
          variant="outline"
          pending={retrying}
          pendingLabel="Trying…"
          onClick={onRetry}
        >
          Try again
        </LoadingButton>
      ) : null}
    </motion.div>
  )
}

/**
 * WakeSendLabel replaces nothing: it sits beside Send while a first message
 * waits for the Agent, and pulses once when Enter is pressed too early.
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
