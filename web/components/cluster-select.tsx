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

/** ClusterSelect switches an organization resource page between Hosted and its clusters. */
export function ClusterSelect({
  clusters,
  value,
  onValueChange,
}: {
  clusters: ResourceCluster[]
  value?: string
  onValueChange?: (target: string) => void
}) {
  const router = useRouter()
  const pathname = usePathname()
  return (
    <Select
      value={value ?? hostedTarget}
      onValueChange={onValueChange ?? ((target) => router.push(targetHref(pathname, target)))}
    >
      <SelectTrigger aria-label="Cluster" className="min-w-40">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectGroup>
          <SelectItem value={hostedTarget}>Hosted</SelectItem>
          {clusters.map(({ id, name, readOnly }) => (
            <SelectItem key={id} value={id} disabled={readOnly}>
              {name}
              {readOnly ? " (read-only)" : null}
            </SelectItem>
          ))}
        </SelectGroup>
      </SelectContent>
    </Select>
  )
}
