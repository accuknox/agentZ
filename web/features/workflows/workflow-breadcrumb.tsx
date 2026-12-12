"use client"

import type { Route } from "next"
import Link from "next/link"
import { useSelectedLayoutSegments } from "next/navigation"
import {
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"

/** Ends the workflow breadcrumb, extending it to Runs and the run on a run page. */
export function WorkflowBreadcrumb({ root, workflowName }: { root: Route; workflowName: string }) {
  const [section, run] = useSelectedLayoutSegments()
  if (section !== "runs" || !run) {
    return (
      <BreadcrumbItem className="min-w-0">
        <BreadcrumbPage className="truncate">{workflowName}</BreadcrumbPage>
      </BreadcrumbItem>
    )
  }
  return (
    <>
      <BreadcrumbItem className="hidden min-w-0 sm:inline-flex">
        <BreadcrumbLink asChild className="truncate">
          <Link href={root}>{workflowName}</Link>
        </BreadcrumbLink>
      </BreadcrumbItem>
      <BreadcrumbSeparator className="hidden sm:block" />
      <BreadcrumbItem>
        <BreadcrumbLink asChild>
          <Link href={`${root}/runs` as Route}>Runs</Link>
        </BreadcrumbLink>
      </BreadcrumbItem>
      <BreadcrumbSeparator />
      <BreadcrumbItem className="min-w-0">
        <BreadcrumbPage className="truncate font-mono">{decodeURIComponent(run)}</BreadcrumbPage>
      </BreadcrumbItem>
    </>
  )
}
