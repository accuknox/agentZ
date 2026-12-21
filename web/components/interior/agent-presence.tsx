"use client"

import { createContext, useContext, useLayoutEffect, useRef } from "react"
import type { AgentAppearance } from "@/lib/gateway/client"
import {
  defaultAgentAppearance,
  mascotNames,
  mascots,
  mascotColors,
} from "@/features/agents/mascots"
import { Skeleton } from "@/components/ui/skeleton"
import styles from "./agent-presence.module.css"
import { mascotMotion, type PresenceState } from "./mascot-motion"

export const AgentAppearanceContext = createContext<AgentAppearance | null>(defaultAgentAppearance)

type PresenceProps = {
  eventId?: string
  replyLength?: number
  state?: PresenceState
  size: number
  mascot?: AgentAppearance["breed"]
  color?: AgentAppearance["color"]
}

const targets = new Map<Element, boolean>()
let observer: IntersectionObserver | undefined

function updateVisibility(target: Element, visible: boolean) {
  const running = visible && !document.hidden
  target.setAttribute("data-running", String(running))
  for (const animation of target.getAnimations({ subtree: true })) {
    if (animation.playState === "finished") continue
    if (running) animation.play()
    else animation.pause()
  }
}

function updateDocumentVisibility() {
  for (const [target, visible] of targets) updateVisibility(target, visible)
}

// AgentPresence reserves the mascot's space until its shared appearance arrives.
export function AgentPresence({
  state = "idle",
  eventId = "",
  replyLength,
  size,
  mascot: selectedMascot,
  color: selectedColor,
}: PresenceProps) {
  const appearance = useContext(AgentAppearanceContext)
  if (appearance === null && selectedMascot === undefined) {
    return (
      <Skeleton
        aria-hidden="true"
        className="shrink-0 rounded-full"
        style={{ width: size, height: size }}
      />
    )
  }
  const identity = appearance ?? defaultAgentAppearance
  return (
    <Mascot
      state={state}
      eventId={eventId}
      replyLength={replyLength}
      size={size}
      mascot={selectedMascot ?? identity.breed}
      color={selectedColor ?? identity.color}
    />
  )
}

// Identity icons stay still and never inherit another agent's chat appearance.
export function AgentAvatar({
  appearance,
  size = 16,
}: {
  appearance: AgentAppearance | undefined
  size?: number
}) {
  const { breed, color } = appearance ?? defaultAgentAppearance
  return (
    <span
      className={styles.bot}
      data-mascot={breed}
      aria-hidden="true"
      style={{ ...mascotColors[color].style, width: size, height: size }}
    >
      <svg viewBox="0 0 124 128" focusable="false">
        <MascotArt mascot={breed} size={size} />
      </svg>
    </span>
  )
}

const greetingFrames = {
  gesture: [
    { transform: "none", offset: 0 },
    { transform: "translateY(1.3px) rotate(5deg) scale(1.025,.96)", offset: 0.2 },
    { transform: "translateY(-1.4px) rotate(-3deg) scale(.98,1.025)", offset: 0.52 },
    { transform: "translateY(.3px) rotate(.5deg)", offset: 0.8 },
    { transform: "none", offset: 1 },
  ],
  eyelid: [
    { opacity: 1, offset: 0 },
    { opacity: 0, offset: 0.18 },
    { opacity: 0, offset: 0.65 },
    { opacity: 1, offset: 0.82 },
    { opacity: 1, offset: 1 },
  ],
  happy: [
    { opacity: 0, offset: 0 },
    { opacity: 1, offset: 0.18 },
    { opacity: 1, offset: 0.65 },
    { opacity: 0, offset: 0.82 },
    { opacity: 0, offset: 1 },
  ],
} satisfies Record<string, Keyframe[]>

function greet(target: HTMLElement) {
  if (document.hidden || !targets.get(target)) return
  for (const [part, frames] of Object.entries(greetingFrames)) {
    const element = target.querySelector(`[data-part=${part}]`)
    if (!element) continue
    for (const animation of element.getAnimations()) {
      if (animation.effect?.getTiming().iterations === 1) animation.cancel()
    }
    const animation = element.animate(frames, {
      duration: 490,
      easing: "linear",
      fill: "both",
    })
    animation.onfinish = () => animation.cancel()
  }
}

// Mascot uses native animation. One observer pauses hidden instances.
function Mascot({
  state,
  size,
  mascot,
  color,
  eventId,
  replyLength,
}: PresenceProps & Required<Pick<PresenceProps, "state" | "mascot" | "color">>) {
  const palette = mascotColors[color]
  const ref = useRef<HTMLSpanElement>(null)
  const motionAllowed = useRef(false)
  const previousState = useRef(state)
  const strokes = useRef<Animation[]>([])
  const interactive = state === "idle"

  // Cancel animations before detachment, when getAnimations still finds them.
  useLayoutEffect(() => {
    const target = ref.current
    if (!target) return
    if (!observer) {
      observer = new IntersectionObserver((entries) => {
        for (const entry of entries) {
          if (!targets.has(entry.target)) continue
          targets.set(entry.target, entry.isIntersecting)
          updateVisibility(entry.target, entry.isIntersecting)
        }
      })
      document.addEventListener("visibilitychange", updateDocumentVisibility)
    }
    targets.set(target, false)
    observer.observe(target)
    return () => {
      for (const animation of target.getAnimations({ subtree: true })) animation.cancel()
      observer?.unobserve(target)
      targets.delete(target)
      if (targets.size !== 0) return
      observer?.disconnect()
      observer = undefined
      document.removeEventListener("visibilitychange", updateDocumentVisibility)
    }
  }, [])

  useLayoutEffect(() => {
    const target = ref.current
    if (!target) return
    target.style.removeProperty("--look-x")
    target.style.removeProperty("--look-y")
    const media = window.matchMedia("(prefers-reduced-motion: reduce)")
    const seed = mascotNames.indexOf(mascot)
    const acknowledge =
      state === "idle" &&
      (previousState.current === "starting" ||
        previousState.current === "waking" ||
        (previousState.current !== "idle" && eventId))
    previousState.current = state
    const start = () => {
      for (const animation of target.getAnimations({ subtree: true })) {
        if (!(animation instanceof CSSTransition)) animation.cancel()
      }
      strokes.current = []
      motionAllowed.current = !media.matches
      if (!motionAllowed.current) return
      const { tracks, duration } = mascotMotion(mascot, state)
      for (const [part, frames] of Object.entries(tracks)) {
        const element = target.querySelector(`[data-part=${part}]`)
        if (!element) continue
        const stroke = element.animate(frames, { duration, fill: "both" })
        stroke.pause()
        strokes.current.push(stroke)
      }
      if (state !== "unwell" && state !== "waking") {
        target
          .querySelector("[data-part=eyelid]")
          ?.animate(
            [1, 1, 0.1, 1, 1].map((scale, index) => ({
              transform: `scaleY(${scale})`,
              offset: [0, 0.55, 0.565, 0.585, 1][index],
            })),
            { duration: 4200 + seed * 270, iterations: Infinity }
          )
          .pause()
      }
      updateVisibility(target, targets.get(target) ?? false)
    }
    start()
    if (acknowledge && motionAllowed.current) greet(target)
    media.addEventListener("change", start)
    return () => media.removeEventListener("change", start)
  }, [eventId, mascot, state])

  // Continue scanning only while new text arrives. Never restart mid-stroke.
  useLayoutEffect(() => {
    const target = ref.current
    if (!replyLength || !target || document.hidden || !targets.get(target)) return
    if (strokes.current[0]?.playState === "finished") {
      for (const stroke of strokes.current) stroke.play()
    }
  }, [replyLength])

  return (
    <span
      ref={ref}
      style={{ ...palette.style, width: size, height: size }}
      className={styles.bot}
      data-mascot={mascot}
      data-state={state}
      data-running="false"
      aria-hidden="true"
      data-interactive={interactive || undefined}
      onPointerMove={
        interactive
          ? (event) => {
              if (!motionAllowed.current) return
              const target = event.currentTarget
              const box = target.getBoundingClientRect()
              target.style.setProperty(
                "--look-x",
                String((event.clientX - box.left) / box.width - 0.5)
              )
              target.style.setProperty(
                "--look-y",
                String((event.clientY - box.top) / box.height - 0.5)
              )
            }
          : undefined
      }
      onPointerLeave={
        interactive
          ? (event) => {
              event.currentTarget.style.removeProperty("--look-x")
              event.currentTarget.style.removeProperty("--look-y")
            }
          : undefined
      }
      onPointerEnter={
        interactive
          ? (event) => {
              if (motionAllowed.current) greet(event.currentTarget)
            }
          : undefined
      }
    >
      <svg viewBox="-5 -6 134 140" focusable="false">
        <g data-part="gesture">
          <g data-part="body">
            <MascotArt mascot={mascot} state={state} size={size} />
          </g>
        </g>
      </svg>
    </span>
  )
}

function MascotArt({
  mascot,
  size,
  state,
}: {
  mascot: AgentAppearance["breed"]
  size: number
  state?: PresenceState
}) {
  const character = mascots[mascot]
  const [x, y, x2, y2] = character.eyes
  const origin = `${(x + x2) / 2}px ${(y + y2) / 2}px`
  // Fixed SVG pivots keep the eyes independent of the animated bounds.
  const eyes = (
    <g data-part="eyelid" style={{ transformBox: "view-box", transformOrigin: origin }}>
      <ellipse
        data-part="near"
        cx={x}
        cy={y}
        rx={size <= 20 ? 7.5 : 6.5}
        ry={size <= 20 ? 11.8 : 10.5}
        style={{ transformBox: "view-box", transformOrigin: `${x}px ${y}px` }}
      />
      <ellipse cx={x2} cy={y2} rx={size <= 20 ? 7 : 6} ry={size <= 20 ? 11.5 : 10} />
    </g>
  )
  const gaze = (
    <g
      data-part="gaze"
      fill="#14142b"
      style={{
        transformBox: "view-box",
        transformOrigin: origin,
        transform: `rotate(${character.tilt}deg)`,
      }}
    >
      {state === "unwell" ? (
        <path
          d={`M${x - 6} ${y + 3}q5 -9 12 -5M${x2 - 6} ${y2 - 2}q7 -4 12 5`}
          fill="none"
          stroke="#14142b"
          strokeWidth="6"
          strokeLinecap="round"
        />
      ) : (
        eyes
      )}
      {state === "idle" && (
        <g
          data-part="happy"
          opacity="0"
          fill="none"
          stroke="#14142b"
          strokeWidth="6"
          strokeLinecap="round"
        >
          <path d={`M${x - 6} ${y + 1}Q${x} ${y - 3} ${x + 6} ${y + 1}`} />
          <path d={`M${x2 - 6} ${y2 + 1}Q${x2} ${y2 - 3} ${x2 + 6} ${y2 + 1}`} />
        </g>
      )}
    </g>
  )
  return (
    <>
      <path data-part="shape" d={character.path} fill="currentColor" />
      <path data-part="fold" d={character.fold} fill="#171035" fillOpacity=".2" />
      {state ? (
        <g
          data-part="face"
          style={{ "--center-gaze": `${62 - (x + x2) / 2}px` } as React.CSSProperties}
        >
          {gaze}
        </g>
      ) : (
        gaze
      )}
    </>
  )
}
