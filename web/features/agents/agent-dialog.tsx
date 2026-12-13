"use client"

import { useState } from "react"
import { Plus } from "lucide-react"
import dynamic from "next/dynamic"
// The closed dialog keeps the editor unmounted. Only its code loads here.
// A lazy fallback would resize the dialog when the editor becomes ready.
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTrigger } from "@/components/ui/dialog"
import { Spinner } from "@/components/ui/spinner"
import { type AgentActionScope } from "@/features/agents/actions"
import type { Agent, AgentOpencodeConfig, Sandbox, Skill } from "@/lib/gateway/client"

export type AgentDialogProps = {
  mode: "create" | "update"
  actionScope: AgentActionScope
  sandboxes: Sandbox[]
  immutableSkills: Skill[]
  initialNextSandboxPageToken: string
  agentName?: string
  initialAutoArchiveHours?: number
  initialAppearance?: Agent["appearance"]
  initialSandboxName?: string
  initialBrowserEnabled?: boolean
  initialMemoryEnabled?: boolean
  initialSkills?: Agent["skills"]
  initialInstruction?: AgentOpencodeConfig["instruction"]
  open?: boolean
  onOpenChangeAction?: (open: boolean) => void
}

const AgentForm = dynamic(() => import("./agent-form"), {
  loading: () => (
    <div className="grid min-h-64 place-items-center">
      <Spinner />
    </div>
  ),
})
export function AgentDialog({ open, onOpenChangeAction, ...props }: AgentDialogProps) {
  const [visible, setVisible] = useState(false)
  const onOpenChange = (open: boolean) => {
    setVisible(open)
    onOpenChangeAction?.(open)
  }

  return (
    <Dialog open={open ?? visible} onOpenChange={onOpenChange}>
      {props.mode === "create" ? (
        <DialogTrigger asChild>
          <Button>
            <Plus />
            New agent
          </Button>
        </DialogTrigger>
      ) : null}
      <DialogContent
        className="flex flex-col gap-0 overflow-hidden p-0 sm:max-w-4xl [&>[data-slot=dialog-close]]:hidden"
        aria-describedby={undefined}
      >
        {(open ?? visible) && <AgentForm {...props} onCloseAction={() => onOpenChange(false)} />}
      </DialogContent>
    </Dialog>
  )
}
