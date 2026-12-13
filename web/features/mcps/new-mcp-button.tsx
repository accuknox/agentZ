"use client"

import { Plus } from "lucide-react"
import { Button } from "@/components/ui/button"
import { resourceLabels } from "@/lib/resource-labels"

import dynamic from "next/dynamic"
import { McpSheetSkeleton } from "./mcp-sheet-skeleton"
import { Suspense, useState, type ComponentProps } from "react"
const McpSheet = dynamic(() => import("./mcp-sheet").then((m) => m.McpSheet))
export function NewMcpButton(props: Omit<ComponentProps<typeof McpSheet>, "setOpen">) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button onClick={() => setOpen(true)}>
        <Plus data-icon="inline-start" />
        {resourceLabels.mcp.action}
      </Button>
      {open && (
        <Suspense fallback={<McpSheetSkeleton onOpenChange={setOpen} />}>
          <McpSheet {...props} setOpen={setOpen} />
        </Suspense>
      )}
    </>
  )
}
