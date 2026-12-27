"use client"

import { type ReactNode, useEffect, useRef, useState } from "react"
import { Activity, Blocks, KeyRound, Mail, Server } from "lucide-react"
import { WizardStepNav } from "@/components/interior/wizard-steps"
import { useReducedMotion } from "@/hooks/use-media-query"
import type { Cluster } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"
import { ClusterPlacement } from "./cluster-placement"

export function ClusterJourney({
  cluster,
  children,
  canRegister,
  orgSlug,
}: {
  cluster?: Cluster
  children?: ReactNode
  canRegister: boolean
  orgSlug: string
}) {
  const state = cluster?.enrollment?.state
  const active = state === "active"
  const waiting = state === "pending"
  const connected = active && cluster?.connection.state === "connected"
  const ready = connected && cluster?.connection.readiness.state === "ready"
  const approved = Boolean(cluster?.encryption_key?.active)
  const enabled = Boolean(cluster?.placement_enabled)
  const steps = [
    { title: "Register", icon: Server, done: Boolean(cluster), message: "Register cluster" },
    {
      title: "Invite",
      icon: Mail,
      done: waiting || active,
      message: "Registered. Create an invitation.",
    },
    {
      title: "Worker",
      icon: <Worker connected={connected} />,
      done: connected,
      message: "Waiting for worker",
    },
    {
      title: "Ready",
      icon: Activity,
      done: ready,
      message: "Worker connected. Waiting for readiness.",
    },
    {
      title: "Key",
      icon: KeyRound,
      done: approved,
      message: "Worker ready. Encryption key not approved.",
    },
    {
      title: "Access",
      icon: Blocks,
      done: enabled,
      message: "Key approved. New workspaces disabled.",
    },
  ]
  const index = steps.findIndex((step) => !step.done)
  const current = steps[index]
  const complete = !current
  const draining = !enabled && Boolean(cluster?.dependencies?.workspaces)
  const skip =
    Boolean(cluster?.removal) ||
    (active && approved && (draining || (!canRegister && !enabled) || (enabled && !ready)))
  const reduced = useReducedMotion()
  const [lastStep, setLastStep] = useState(skip ? undefined : current?.title)
  if ((skip || (complete && reduced)) && lastStep) setLastStep(undefined)
  if (!skip && current && current.title !== lastStep) setLastStep(current.title)
  const list = useWorkerMotion(waiting && !reduced && !skip)
  const content = useRef<HTMLDivElement>(null)

  let issue: string | undefined
  if (state === "expired") issue = "Invitation expired"
  if (state === "rejected") issue = "Join rejected"
  if (state === "disconnected") issue = cluster?.joined ? "Disconnected" : "Invitation canceled"
  if (active && !connected) issue = "Worker not connected"
  if (connected && cluster?.connection.readiness.state === "not_ready")
    issue = "Worker connected. Not ready."

  return (
    <>
      <span className="sr-only" role="status" aria-atomic="true">
        {skip ? null : (issue ?? current?.message ?? "Setup complete")}
      </span>
      {lastStep ? (
        <div
          className={cn(
            "border-t",
            !cluster && "border-b",
            complete &&
              "animate-out duration-300 fill-mode-forwards [animation-delay:700ms] fade-out slide-out-to-top-1"
          )}
          onAnimationEnd={(event) => {
            if (!complete || event.target !== event.currentTarget) return
            const offset = event.currentTarget.offsetHeight
            setLastStep(undefined)
            content.current?.animate(
              [{ transform: `translateY(${offset}px)` }, { transform: "translateY(0)" }],
              { duration: 300, easing: "ease-out" }
            )
          }}
        >
          <div className="py-5 @lg:py-6">
            <WizardStepNav
              ref={list}
              label="Cluster setup"
              currentIndex={index}
              steps={steps.map((step) => ({ ...step, id: step.title }))}
              issue={Boolean(issue)}
              waiting={waiting}
            />
          </div>
          {cluster && lastStep === "Access" && canRegister ? (
            <div className="md:px-2">
              <ClusterPlacement
                clusterId={cluster.id}
                orgSlug={orgSlug}
                canRegister
                enabled={enabled}
              />
            </div>
          ) : null}
        </div>
      ) : null}
      {children ? <div ref={content}>{children}</div> : null}
    </>
  )
}

function useWorkerMotion(waiting: boolean) {
  const list = useRef<HTMLOListElement>(null)

  useEffect(() => {
    if (!waiting || !list.current) return
    const animations = Array.from(list.current.querySelectorAll("[data-layer]"), (layer, index) =>
      layer.animate(
        [
          { transform: "translateY(0)" },
          { transform: "translateY(-5px)" },
          { transform: "translateY(0)" },
        ],
        { duration: 1800, delay: index * 180, easing: "ease-in-out", iterations: Infinity }
      )
    )
    const signal = list.current.querySelector("[data-signal]")
    if (signal)
      animations.push(
        signal.animate([{ transform: "translateX(-100%)" }, { transform: "translateX(100cqw)" }], {
          duration: 1800,
          iterations: Infinity,
          easing: "ease-in-out",
        })
      )
    const halo = list.current.querySelector("[data-halo]")
    if (halo)
      animations.push(
        halo.animate(
          [
            { transform: "scale(.65)", opacity: 0.45 },
            { transform: "scale(1.35)", opacity: 0 },
          ],
          { duration: 1800, iterations: Infinity, easing: "ease-out" }
        )
      )
    const sync = () => {
      for (const animation of animations) {
        if (document.hidden) animation.pause()
        else animation.play()
      }
    }
    sync()
    document.addEventListener("visibilitychange", sync)
    return () => {
      document.removeEventListener("visibilitychange", sync)
      for (const animation of animations) animation.cancel()
    }
  }, [waiting])

  return list
}

function Worker({ connected }: { connected: boolean }) {
  return (
    <svg
      className="relative size-12 overflow-visible @lg:size-16"
      viewBox="0 0 64 64"
      stroke="currentColor"
      strokeWidth="1.6"
      strokeLinejoin="round"
    >
      {[2, 1, 0].map((level) => (
        <g data-layer key={level}>
          <g
            style={{ transform: `translateY(${level * (connected ? 9 : 12)}px)` }}
            className="motion-safe:transition-transform motion-safe:duration-500 motion-safe:ease-[cubic-bezier(.24,1.6,.46,1)]"
          >
            <path className="fill-background" d="M10 17 32 7l22 10v7L32 34 10 24Z" />
            <path fill="currentColor" fillOpacity=".12" d="M10 17 32 7l22 10-22 10Z" />
            <path fill="currentColor" fillOpacity=".28" d="M32 27 54 17v7L32 34Z" />
            <path strokeLinecap="round" d="m15 23 4 1.8" />
            <circle cx="48" cy="23.5" r="1.25" fill="currentColor" stroke="none" />
          </g>
        </g>
      ))}
    </svg>
  )
}
