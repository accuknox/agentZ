"use client"

import { useRouter } from "@bprogress/next/app"
import { usePathname } from "next/navigation"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { hostedTarget, targetHref } from "@/lib/resource-target"
import type { ResourceCluster } from "@/data/resource-target"
import { cn } from "@/lib/utils"

/**
 * ClusterSelect chooses between Hosted and the organization's clusters. By default it switches
 * an organization resource page; a form passes its own value and handler instead.
 */
export function ClusterSelect({
  clusters,
  value,
  onValueChange,
  disabled,
  id,
  describedBy,
  className,
}: {
  /** A read-only cluster cannot be chosen. Its message says why. */
  clusters: (ResourceCluster & { message?: string })[]
  value?: string
  onValueChange?: (target: string) => void
  disabled?: boolean
  /** Set when a visible label names the select. */
  id?: string
  describedBy?: string
  className?: string
}) {
  const router = useRouter()
  const pathname = usePathname()
  return (
    <Select
      disabled={disabled}
      value={value ?? hostedTarget}
      onValueChange={onValueChange ?? ((target) => router.push(targetHref(pathname, target)))}
    >
      <SelectTrigger
        aria-describedby={describedBy}
        aria-label={id ? undefined : "Cluster"}
        className={cn("min-w-40", className)}
        id={id}
      >
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectGroup>
          <SelectItem value={hostedTarget}>Hosted</SelectItem>
          {clusters.map(({ id, name, readOnly, message = "read-only" }) => (
            <SelectItem key={id} value={id} disabled={readOnly}>
              {name}
              {readOnly ? <span className="text-xs"> · {message}</span> : null}
            </SelectItem>
          ))}
        </SelectGroup>
      </SelectContent>
    </Select>
  )
}
