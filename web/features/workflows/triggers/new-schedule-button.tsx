"use client"

import * as React from "react"
import { Plus } from "lucide-react"
import { Button } from "@/components/ui/button"
import type { createWorkflowScheduleFormAction } from "@/features/workflows/triggers/actions"
import type { ScopedAction } from "./schedule-sheet"
import dynamic from "next/dynamic"
import { ScheduleSheetSkeleton } from "./schedule-sheet-skeleton"
const ScheduleSheet = dynamic(() => import("./schedule-sheet").then((m) => m.ScheduleSheet))

export function NewScheduleButton({
  agentName,
  workflowName,
  createWorkflowScheduleAction,
  workspaceId,
}: {
  agentName: string
  workflowName: string
  createWorkflowScheduleAction: ScopedAction<typeof createWorkflowScheduleFormAction>
  workspaceId: string
}) {
  const [open, setOpen] = React.useState(false)
  return (
    <>
      <Button onClick={() => setOpen(true)}>
        <Plus data-icon="inline-start" />
        New schedule
      </Button>
      {open && (
        <React.Suspense fallback={<ScheduleSheetSkeleton onOpenChange={setOpen} />}>
          <ScheduleSheet
            agentName={agentName}
            workflowName={workflowName}
            saveWorkflowScheduleAction={createWorkflowScheduleAction}
            workspaceId={workspaceId}
            onOpenChangeAction={setOpen}
          />
        </React.Suspense>
      )}
    </>
  )
}
