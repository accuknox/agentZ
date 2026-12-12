"use client"

import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { cn } from "@/lib/utils"

type PresencePerson = { id: string; name: string; src?: string }

const entering = "transition-transform duration-200 ease-out animate-in fade-in-0 zoom-in-[0.86]"

export function PresenceAvatars({
  people,
  max = 3,
  size = 24,
  overlap = 7,
  label = "Participants",
  className,
}: {
  people: readonly PresencePerson[]
  max?: number
  size?: number
  overlap?: number
  label?: string
  className?: string
}) {
  const visible = people.slice(0, Math.max(1, max))
  const hidden = people.slice(visible.length)
  const step = size - overlap
  const chip = size + 8
  let width = 0
  if (visible.length > 0) {
    width = hidden.length ? visible.length * step + chip : (visible.length - 1) * step + size
  }

  return (
    <span
      role="group"
      aria-label={label}
      className={cn("inline-flex shrink-0 items-center", className)}
    >
      <span
        aria-hidden="true"
        className="relative block shrink-0 overflow-hidden transition-[width] duration-200 ease-out"
        style={{ height: size, width }}
      >
        {visible.map((person, index) => (
          <span
            key={person.id}
            title={person.name}
            className={cn("absolute top-0 left-0", entering)}
            style={{
              width: size,
              height: size,
              zIndex: visible.length - index,
              translate: `${index * step}px 0`,
            }}
          >
            <Avatar className="size-full">
              <AvatarImage alt="" src={person.src} />
              <AvatarFallback style={{ fontSize: size / 2 }}>
                {person.name
                  .trim()
                  .split(/\s+/)
                  .slice(0, 2)
                  .map((word) => Array.from(word)[0]?.toUpperCase())
                  .join("") || "?"}
              </AvatarFallback>
            </Avatar>
          </span>
        ))}
        {hidden.length > 0 ? (
          <span
            title={hidden.map((person) => person.name).join(", ")}
            className={cn(
              "absolute top-0 left-0 grid place-items-center rounded-full bg-sidebar-control-surface text-[10px] text-sidebar-muted-foreground ring-2 ring-sidebar",
              entering
            )}
            style={{ width: chip, height: size, translate: `${visible.length * step}px 0` }}
          >
            +{hidden.length > 99 ? "99+" : hidden.length}
          </span>
        ) : null}
      </span>
      <span className="sr-only">{people.map((person) => person.name).join(", ")}</span>
    </span>
  )
}
