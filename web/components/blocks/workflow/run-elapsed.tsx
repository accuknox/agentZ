"use client"

import * as React from "react"
import { ValueFlash } from "@/components/interior/value-flash"
import { elapsedSeconds, formatDurationSeconds } from "@/lib/format"
import type { WorkflowRunDetail } from "@/lib/gateway/client"

const clock = { now: 0, timer: 0, listeners: new Set<() => void>() }

function tick() {
  clock.now = Date.now()
  for (const notify of clock.listeners) notify()
}

function subscribe(listener: () => void) {
  clock.listeners.add(listener)
  if (clock.listeners.size === 1) {
    clock.now = Date.now()
    clock.timer = window.setInterval(tick, 1000)
    // Background tabs throttle the interval; catch up as soon as they show.
    document.addEventListener("visibilitychange", tick)
  }
  return () => {
    clock.listeners.delete(listener)
    if (clock.listeners.size) return
    window.clearInterval(clock.timer)
    document.removeEventListener("visibilitychange", tick)
    clock.now = 0
  }
}

const idle = () => () => {}

/**
 * useNow reads one shared clock that ticks every second while anything live
 * shows it. It is 0 until the first live reader subscribes, including during
 * hydration.
 */
export function useNow(live: boolean) {
  return React.useSyncExternalStore(
    live ? subscribe : idle,
    () => clock.now,
    () => 0
  )
}

/** RunElapsed shows a run's duration, counting up while it runs. */
export function RunElapsed({
  status,
  started_at,
  completed_at,
  duration_seconds,
}: Pick<WorkflowRunDetail, "status" | "started_at" | "completed_at" | "duration_seconds">) {
  const running = status === "Running" && started_at !== undefined && completed_at === undefined
  const now = useNow(running)

  let seconds = duration_seconds
  if (seconds === undefined && started_at !== undefined) {
    if (completed_at !== undefined) {
      seconds = elapsedSeconds(Date.parse(completed_at) - Date.parse(started_at))
    } else if (running && now > 0) {
      seconds = elapsedSeconds(now - Date.parse(started_at))
    }
  }

  if (seconds !== undefined) {
    return (
      <ValueFlash value={seconds} className="tabular-nums">
        {formatDurationSeconds(seconds)}
      </ValueFlash>
    )
  }

  return (
    <span className="text-muted-foreground">
      {status === "Pending" && started_at === undefined
        ? "Not started"
        : running
          ? "..."
          : "Unavailable"}
    </span>
  )
}
