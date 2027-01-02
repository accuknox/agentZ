"use client"

import { type ReactNode, useEffect, useRef } from "react"
import { ExternalLink } from "lucide-react"
import { useReducedMotion } from "@/hooks/use-media-query"
import { cn } from "@/lib/utils"

export function SetupPanel({
  actions,
  children,
  description,
  guide,
  id,
  status,
  title,
}: {
  actions?: ReactNode
  children?: ReactNode
  description: ReactNode
  guide?: { href: string; label: string }
  id: string
  status: ReactNode
  title: string
}) {
  return (
    <section aria-labelledby={id} className="border-t px-4 py-6 md:px-6">
      <div className="grid items-center gap-x-12 gap-y-8 lg:grid-cols-[minmax(0,40rem)_minmax(0,1fr)]">
        <div className="flex min-w-0 flex-col gap-5">
          <div className="space-y-1.5">
            <div className="flex flex-wrap items-baseline gap-x-4 gap-y-1">
              <h2 className="text-lg font-medium" id={id}>
                {title}
              </h2>
              {guide ? (
                <a
                  className="inline-flex items-center gap-1 text-sm font-medium text-primary underline-offset-4 hover:underline"
                  href={guide.href}
                  rel="noreferrer"
                  target="_blank"
                >
                  {guide.label}
                  <ExternalLink aria-hidden className="size-3.5" />
                </a>
              ) : null}
            </div>
            <div className="max-w-2xl text-sm text-muted-foreground">{description}</div>
          </div>
          {children}
          {actions ? <div className="flex flex-wrap items-center gap-2 pt-1">{actions}</div> : null}
        </div>
        {status}
      </div>
    </section>
  )
}

const dots = { offline: "bg-muted-foreground/40", waiting: "bg-primary", online: "bg-success" }

type WorkerState = keyof typeof dots

export function WorkerStatus({ label, state }: { label: string; state: WorkerState }) {
  const waiting = state === "waiting"
  return (
    <aside
      aria-label="Worker status"
      className="flex flex-col items-center justify-center gap-4 text-center"
    >
      <WorkerIllustration state={state} />
      <p className="flex items-center justify-center gap-2 text-sm font-medium">
        <span className="relative flex size-2">
          {waiting ? (
            <span className="absolute inline-flex size-full rounded-full bg-primary/60 motion-safe:animate-ping" />
          ) : null}
          <span className={cn("relative inline-flex size-2 rounded-full", dots[state])} />
        </span>
        {label}
      </p>
    </aside>
  )
}

const docs = "https://github.com/accuknox/agentz/blob/main/docs/self-hosting-guide"
export const prerequisitesGuide = { href: `${docs}/prerequisites.md`, label: "Prerequisites guide" }
export const workerGuide = { href: `${docs}/worker.md`, label: "Worker guide" }

function WorkerIllustration({ state }: { state: WorkerState }) {
  const svg = useWorkerMotion(state === "waiting")
  return (
    <svg
      ref={svg}
      aria-hidden
      className={cn(
        "size-24 overflow-visible",
        state === "offline" ? "text-muted-foreground/50" : "text-primary"
      )}
      viewBox="0 0 64 64"
      stroke="currentColor"
      strokeWidth="1.2"
      strokeLinejoin="round"
    >
      {[2, 1, 0].map((level) => (
        <g data-layer key={level}>
          <g style={{ transform: `translateY(${level * 12}px)` }}>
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

function useWorkerMotion(waiting: boolean) {
  const svg = useRef<SVGSVGElement>(null)
  const reduced = useReducedMotion()
  const moving = waiting && !reduced

  useEffect(() => {
    if (!moving || !svg.current) return
    const animations = Array.from(svg.current.querySelectorAll("[data-layer]"), (layer, index) =>
      layer.animate(
        [
          { transform: "translateY(0)" },
          { transform: "translateY(-5px)" },
          { transform: "translateY(0)" },
        ],
        { duration: 1800, delay: index * 180, easing: "ease-in-out", iterations: Infinity }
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
  }, [moving])

  return svg
}
