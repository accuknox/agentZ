import { type LegendListRef } from "@legendapp/list/react"
import { type TimelineRow } from "@/features/transcript/timeline"
import { cn } from "@/lib/utils"
import { type RefObject, useEffect, useMemo, useRef, useState } from "react"

export function QuickTurnNav({
  listRef,
  rows,
  onNavigate,
}: {
  listRef: RefObject<LegendListRef | null>
  rows: TimelineRow[]
  onNavigate: () => void
}) {
  const [active, setActive] = useState<number>()
  const [viewportWidth, setViewportWidth] = useState(0)
  const navRef = useRef<HTMLElement>(null)
  const turns = useMemo(() => {
    const items: {
      assistantText: string | undefined
      key: string
      rowIndex: number
      text: string
    }[] = []

    for (const [rowIndex, row] of rows.entries()) {
      if (row.type === "user") {
        items.push({ assistantText: undefined, key: row.key, rowIndex, text: row.text })
        continue
      }
      if (row.type !== "assistant") continue

      const text = row.entries.find((entry) => entry.type === "text")?.content
      const item = items.at(-1)
      if (item && text !== undefined) item.assistantText = text
    }

    return items
  }, [rows])
  const hasTurns = turns.length >= 2

  useEffect(() => {
    const viewport = navRef.current?.parentElement
    if (!viewport) return

    setViewportWidth(viewport.clientWidth)
    const observer = new ResizeObserver(() => setViewportWidth(viewport.clientWidth))
    observer.observe(viewport)

    return () => observer.disconnect()
  }, [hasTurns])

  if (!hasTurns) return null

  const gutter = Math.max(0, (viewportWidth - Math.min(viewportWidth, 768)) / 2)
  const hitWidth = Math.max(0, Math.min(40, Math.floor(gutter) - 12))
  const turnIndexAt = (clientY: number, rail: HTMLElement) => {
    const rect = rail.getBoundingClientRect()
    const progress = Math.max(0, Math.min(1, (clientY - rect.top) / rect.height))
    return Math.round(progress * (turns.length - 1))
  }
  const selected = active === undefined ? undefined : turns[active]
  const previewWords = selected?.assistantText?.match(/\S+/g)
  const selectedTop = active === undefined ? 0 : (active / (turns.length - 1)) * 100
  const previewOffset = active === 0 ? "0%" : active === turns.length - 1 ? "-100%" : "-50%"

  return (
    <nav
      aria-label="Chat turns"
      className={cn(
        "pointer-events-none absolute inset-y-0 left-0 z-40 hidden w-18 pointer-fine:block",
        gutter >= 48
          ? "opacity-100"
          : "opacity-0 transition-opacity duration-150 focus-within:opacity-100 hover:opacity-100"
      )}
      ref={navRef}
    >
      <button
        aria-label={
          selected ? `Jump to message: ${selected.text || "Attachment"}` : "Jump to a message"
        }
        className={cn(
          "absolute top-1/2 left-3 -translate-y-1/2 cursor-pointer bg-transparent focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background focus-visible:outline-none",
          hitWidth > 0 ? "pointer-events-auto" : "pointer-events-none"
        )}
        onBlur={() => setActive(undefined)}
        onClick={(event) => {
          const turn = turns[turnIndexAt(event.clientY, event.currentTarget)]
          if (!turn) return

          onNavigate()
          void listRef.current?.scrollToIndex({
            animated: true,
            index: turn.rowIndex,
            viewOffset: 24,
          })
          event.currentTarget.blur()
        }}
        onFocus={() => setActive((current) => current ?? 0)}
        onKeyDown={(event) => {
          if (event.key === "ArrowDown") {
            event.preventDefault()
            setActive((current) => Math.min((current ?? 0) + 1, turns.length - 1))
            return
          }
          if (event.key === "ArrowUp") {
            event.preventDefault()
            setActive((current) => Math.max((current ?? 0) - 1, 0))
            return
          }
          if (event.key === "Home" || event.key === "End") {
            event.preventDefault()
            setActive(event.key === "Home" ? 0 : turns.length - 1)
            return
          }
          if ((event.key === "Enter" || event.key === " ") && selected) {
            event.preventDefault()
            onNavigate()
            void listRef.current?.scrollToIndex({
              animated: true,
              index: selected.rowIndex,
              viewOffset: 24,
            })
          }
        }}
        onMouseDown={(event) => event.preventDefault()}
        onMouseLeave={() => setActive(undefined)}
        onMouseMove={(event) => setActive(turnIndexAt(event.clientY, event.currentTarget))}
        style={{
          height: `min(${Math.max(1, (turns.length - 1) * 8)}px, calc(100vh - 18rem))`,
          width: selected ? "22rem" : hitWidth,
        }}
        type="button"
      >
        <div className="absolute top-0 left-3 h-full w-px bg-border/15" />
        {turns.map((turn, index) => (
          <span
            aria-hidden="true"
            className={cn(
              "absolute left-0 h-0.5 -translate-y-1/2 rounded-full bg-muted-foreground/35 transition-[background-color,width] duration-150",
              active === index
                ? "w-6 bg-muted-foreground/75"
                : active !== undefined && Math.abs(active - index) === 1
                  ? "w-4"
                  : active !== undefined && Math.abs(active - index) === 2
                    ? "w-2.5"
                    : "w-2"
            )}
            key={turn.key}
            style={{ top: `${(index / (turns.length - 1)) * 100}%` }}
          />
        ))}
        {selected ? (
          <span
            className="pointer-events-auto absolute left-8 w-80 cursor-text select-text"
            onClick={(event) => event.stopPropagation()}
            onMouseDown={(event) => event.stopPropagation()}
            onMouseMove={(event) => event.stopPropagation()}
            style={{ top: `${selectedTop}%`, transform: `translateY(${previewOffset})` }}
          >
            <span className="block rounded-xl bg-popover/90 p-3 text-left text-popover-foreground shadow-xl ring-1 ring-foreground/10 backdrop-blur-xl">
              <span className="block truncate text-sm leading-5 font-medium">
                {selected.text || "Attachment"}
              </span>
              {previewWords?.length ? (
                <span className="mt-1 block text-sm leading-5 text-muted-foreground">
                  {previewWords.slice(0, 30).join(" ")}
                  {previewWords.length > 30 ? "..." : null}
                </span>
              ) : null}
            </span>
          </span>
        ) : null}
      </button>
    </nav>
  )
}
