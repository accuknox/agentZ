"use client"

import dynamic from "next/dynamic"
import { useQuery } from "@tanstack/react-query"
import { FolderCode, GitBranch, TerminalSquare } from "lucide-react"
import { toast } from "sonner"
import { authClient } from "@/lib/auth-client"
import { useAgentReadinessState } from "@/components/agent-readiness"
import { Workspace } from "@/features/chat/workspace"
import { Spinner } from "@/components/ui/spinner"
import { Skeleton } from "@/components/ui/skeleton"
import { Button } from "@/components/ui/button"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { type CodingThread } from "@/lib/gateway/client"
import { codingGitOptions } from "@/lib/coding/review"

const GitChanges = dynamic(() => import("./git").then((module) => module.GitChanges), {
  ssr: false,
  loading: () => (
    <div role="status" aria-label="Loading repository" className="flex min-h-0 flex-1 flex-col">
      <div className="flex shrink-0 flex-wrap items-center gap-1.5 border-b p-2">
        <Skeleton className="h-7 w-32" />
        <span className="flex-1" />
        <div className="flex items-center gap-1">
          <Skeleton className="size-7" />
          <Skeleton className="size-7" />
        </div>
        <div className="ml-auto flex flex-wrap items-center justify-end gap-1.5">
          <Skeleton className="h-7 w-16" />
          <Skeleton className="h-7 w-16" />
          <Skeleton className="h-7 w-28" />
        </div>
      </div>
      <div className="flex min-h-0 flex-1 flex-col">
        <Skeleton className="m-3 h-8 rounded-lg" />
        {Array.from({ length: 3 }, (_, index) => (
          <div key={index} className="flex h-8 items-center gap-2 px-3">
            <Skeleton className="size-4" />
            <Skeleton className="size-3.5" />
            <Skeleton className="h-4 w-1/2" />
            <Skeleton className="ml-auto h-4 w-8" />
          </div>
        ))}
      </div>
    </div>
  ),
})

const CodingTerminal = dynamic(() => import("./terminal").then((module) => module.CodingTerminal), {
  ssr: false,
  loading: () => (
    <div role="status" className="flex items-center gap-2 p-3 text-xs text-muted-foreground">
      <Spinner /> Opening terminal...
    </div>
  ),
})

export function CodingWorkspace({
  thread,
  workspaceId,
  onPreviewerOpenChange,
}: {
  thread: CodingThread
  workspaceId: string
  onPreviewerOpenChange: (open: boolean) => void
}) {
  const { data: actor } = authClient.useSession()
  const tree = thread.worktree
  const readiness = useAgentReadinessState(tree.agent_name, workspaceId)
  const git = codingGitOptions(workspaceId, tree.id, actor?.user.id)
  const status = useQuery({
    ...git,
    enabled: git.enabled && readiness.kind === "idle",
    refetchInterval: 30_000,
  })
  const data = status.data

  return (
    <Workspace
      agentName={tree.agent_name}
      sessionId={thread.session_id}
      workspaceId={workspaceId}
      onPreviewerOpenChange={onPreviewerOpenChange}
      initialTool="changes"
      tools={[
        {
          id: "changes",
          label: "Changes",
          icon: GitBranch,
          count: data?.files.length,
          render: ({ visible, expanded, onExpand }) => (
            <GitChanges
              thread={thread}
              workspaceId={workspaceId}
              status={status}
              visible={visible}
              expanded={expanded}
              onExpand={onExpand}
            />
          ),
        },
        {
          id: "terminal",
          label: "Terminal",
          icon: TerminalSquare,
          render: ({ visible, onClose }) => (
            <CodingTerminal
              key={`${workspaceId}:${tree.agent_name}:${thread.session_id}:${tree.directory}`}
              agentName={tree.agent_name}
              sessionId={thread.session_id}
              directory={tree.directory}
              workspaceId={workspaceId}
              visible={visible}
              onLastTerminalClosed={onClose}
            />
          ),
        },
      ]}
      footer={
        <footer className="flex h-9 shrink-0 items-center gap-2 border-t bg-muted/20 px-2 text-[11px] text-muted-foreground">
          {data ? (
            <div className="flex min-w-0 flex-1 items-center gap-2">
              <span
                className="flex min-w-0 flex-1 items-center gap-2"
                title="Branch selection is fixed for this conversation"
              >
                <GitBranch className="size-3.5 shrink-0" />
                <span className="truncate">{data.branch || "Detached HEAD"}</span>
              </span>
              <button
                className="font-mono text-xs text-muted-foreground hover:text-foreground"
                aria-label="Copy commit hash"
                title="Copy commit hash"
                onClick={() =>
                  void navigator.clipboard
                    .writeText(data.head)
                    .then(() => toast.success("Commit hash copied"))
                    .catch(() => toast.error("Could not copy commit hash"))
                }
              >
                {data.head.slice(0, 7)}
              </button>
            </div>
          ) : (
            <span className="min-w-0 flex-1 truncate" title={tree.branch}>
              {tree.branch}
            </span>
          )}
          <Tooltip>
            <TooltipTrigger asChild>
              <Button
                aria-label="Copy worktree path"
                variant="ghost"
                size="icon-xs"
                onClick={() =>
                  void navigator.clipboard
                    .writeText(tree.directory)
                    .then(() => toast.success("Worktree path copied"))
                    .catch(() => toast.error("Could not copy path"))
                }
              >
                <FolderCode />
              </Button>
            </TooltipTrigger>
            <TooltipContent side="top">Copy worktree path</TooltipContent>
          </Tooltip>
        </footer>
      }
    />
  )
}
