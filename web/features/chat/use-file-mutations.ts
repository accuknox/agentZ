import * as React from "react"
import { useMutation, useQueryClient, type QueryKey } from "@tanstack/react-query"
import { toast } from "sonner"
import { renameAgentEntryMutation } from "@/lib/gateway/client/@tanstack/react-query.gen"
import { agentFilesQueryOptions } from "./file-queries"
import { useFileWorkspace } from "./file-workspace-store"
import type { Draft } from "./file-editor"

export function useFileMutations({
  agentName,
  workspaceId,
  workspaceKey,
  root,
  searchQueryKey,
}: {
  agentName: string
  workspaceId: string
  workspaceKey: string
  root: string
  searchQueryKey: QueryKey
}) {
  const queryClient = useQueryClient()
  const { moveEntry, deleteEntry } = useFileWorkspace()
  const [drafts, setDrafts] = React.useState<Record<string, Draft>>({})

  function applyChange(path: string, target?: string) {
    setDrafts((current) => {
      let next: Record<string, Draft> | undefined
      for (const [key, draft] of Object.entries(current)) {
        if (key !== path && !key.startsWith(path + "/")) continue
        next ??= { ...current }
        delete next[key]
        if (target !== undefined) next[target + key.slice(path.length)] = draft
      }
      return next ?? current
    })
    if (target === undefined) deleteEntry(workspaceKey, path)
    else moveEntry(workspaceKey, path, target)
  }

  const {
    isPending: movePending,
    mutate: move,
    variables: moveVariables,
  } = useMutation({
    ...renameAgentEntryMutation(),
    onError: (error) => toast.error("Could not move entry", { description: error.message }),
    onSuccess: async (_, variables) => {
      const path = variables.body.path
      const target = variables.body.target
      const sourceSlash = path.lastIndexOf("/")
      const targetSlash = target.lastIndexOf("/")
      const sourceDirectory = sourceSlash === -1 ? "." : path.slice(0, sourceSlash)
      const targetDirectory = targetSlash === -1 ? "." : target.slice(0, targetSlash)

      await Promise.allSettled([
        queryClient.invalidateQueries({
          queryKey: agentFilesQueryOptions(agentName, workspaceId, root, sourceDirectory).queryKey,
        }),
        queryClient.invalidateQueries({
          queryKey: agentFilesQueryOptions(agentName, workspaceId, root, targetDirectory).queryKey,
        }),
        queryClient.invalidateQueries({ queryKey: searchQueryKey }),
      ])
      applyChange(path, target)
      toast.success(`Moved ${path.slice(path.lastIndexOf("/") + 1)}`)
    },
  })
  const moveOperation =
    movePending && moveVariables
      ? {
          directory: moveVariables.body.target.includes("/")
            ? moveVariables.body.target.slice(0, moveVariables.body.target.lastIndexOf("/"))
            : ".",
          path: moveVariables.body.path,
        }
      : null
  const moveFile = React.useCallback(
    (path: string, directory: string) => {
      if (!path) return

      const name = path.slice(path.lastIndexOf("/") + 1)
      const target = directory === "." ? name : `${directory}/${name}`
      if (
        target === path ||
        directory === path ||
        directory.startsWith(`${path}/`) ||
        movePending
      ) {
        return
      }

      move({
        body: { path, target },
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName },
      })
    },
    [agentName, move, movePending, workspaceId]
  )
  return { drafts, setDrafts, movePending, moveOperation, moveFile, applyChange }
}
