import { useState, type ReactNode } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { ChevronRightIcon } from "lucide-react"
import { cn } from "@/lib/utils"

export function ActivityEntry({
  scope,
  label,
  summary,
  children,
}: {
  scope: string
  label: string
  summary: ReactNode
  children?: ReactNode
}) {
  const queryClient = useQueryClient()
  const key = ["chatActivityEntry", scope]
  const [expanded, setExpanded] = useState(() => queryClient.getQueryData<boolean>(key) ?? false)
  return (
    <section aria-label={label} className="py-1 text-sm">
      <button
        type="button"
        aria-expanded={children ? expanded : undefined}
        disabled={!children}
        onClick={() => {
          setExpanded(!expanded)
          queryClient.setQueryData(key, !expanded)
        }}
        className="flex min-h-6 w-full min-w-0 items-center gap-1.5 rounded-md text-left text-muted-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background enabled:hover:text-foreground"
      >
        {summary}
        {children ? (
          <ChevronRightIcon
            aria-hidden
            className={cn(
              "size-3 shrink-0 transition-transform duration-150 motion-reduce:transition-none",
              expanded && "rotate-90"
            )}
          />
        ) : null}
      </button>
      {expanded && children ? <div className="ms-2 mt-1 border-s ps-4">{children}</div> : null}
    </section>
  )
}
