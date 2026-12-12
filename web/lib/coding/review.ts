import { type QueryClient, queryOptions, skipToken } from "@tanstack/react-query"
import {
  runCodingGit,
  getCodingThread,
  listCodingOperations,
  startCodingOperation,
  type CodingOperationRequest,
  type CodingGitRequest,
  type CodingGitResult,
  type CodingGitComparison,
  type CodingGitStash,
  type CodingThread,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import type { GitParseResult, ParsedGitPatch } from "./review.worker"

export async function runWorkspaceGit(
  workspaceId: string,
  worktreeId: string,
  body: CodingGitRequest,
  signal?: AbortSignal
) {
  const result = await runCodingGit({
    baseUrl: await getGatewayBaseURL(),
    headers: { "X-AgentZ-Workspace-ID": workspaceId },
    path: { worktreeId },
    body,
    signal,
  })
  if (result.error) throw new Error(result.error.message)
  return result.data
}

export function codingThreadOptions(workspaceId: string, agentName: string, sessionId: string) {
  return queryOptions({
    queryKey: ["coding", "thread", workspaceId, agentName, sessionId] as const,
    queryFn: async ({ signal }) => {
      const { data } = await getCodingThread({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName, sessionId },
        signal,
        throwOnError: true,
      })
      return data
    },
    staleTime: 60_000,
    retry: false,
  })
}

export function codingGitOptions(
  workspaceId: string,
  worktreeId: string | undefined,
  userId: string | undefined
) {
  return queryOptions({
    queryKey: ["coding", "git", workspaceId, worktreeId, userId] as const,
    queryFn: worktreeId
      ? ({ signal }) => runWorkspaceGit(workspaceId, worktreeId, { operation: "status" }, signal)
      : skipToken,
    enabled: !!worktreeId && !!userId,
  })
}

export function gitQueries(
  {
    thread,
    workspaceId,
    visible,
    expanded,
  }: { thread: CodingThread; workspaceId: string; visible: boolean; expanded: boolean },
  comparison: CodingGitComparison,
  stash: CodingGitStash | undefined,
  stashPicker: boolean
) {
  const queryKey = ["coding", "review", workspaceId, thread.worktree.id, comparison, stash?.oid]
  return {
    review: queryOptions({
      queryKey,
      enabled: visible && expanded,
      staleTime: Infinity,
      gcTime: 30_000,
      refetchOnWindowFocus: false,
      structuralSharing: false,
      queryFn: async ({ signal, queryKey, client: queryClient }): Promise<ParsedGitPatch[]> => {
        const response = await runWorkspaceGit(
          workspaceId,
          thread.worktree.id,
          { operation: "diff", comparison, stash: stash?.oid },
          signal
        )
        const patches = response.patches ?? []
        const previous = new Map(
          queryClient.getQueryData<ParsedGitPatch[]>(queryKey)?.map((file) => [file.path, file])
        )
        const changed = patches.filter(
          (file) => previous.get(file.path)?.revision !== file.revision
        )
        if (changed.length) {
          const parsed = await new Promise<ParsedGitPatch[]>((resolve, reject) => {
            const worker = new Worker(new URL("./review.worker.ts", import.meta.url), {
              type: "module",
            })
            const abort = () => {
              worker.terminate()
              reject(new DOMException("Review canceled", "AbortError"))
            }
            signal.addEventListener("abort", abort, { once: true })
            worker.onmessage = ({ data }: MessageEvent<GitParseResult>) => {
              worker.terminate()
              signal.removeEventListener("abort", abort)
              if ("error" in data) reject(new Error(data.error))
              else resolve(data.files)
            }
            worker.onerror = () => {
              worker.terminate()
              signal.removeEventListener("abort", abort)
              reject(new Error("Could not start the diff parser"))
            }
            worker.postMessage(changed)
            if (signal.aborted) abort()
          })
          for (const file of parsed) {
            file.version = (previous.get(file.path)?.version ?? 0) + 1
            previous.set(file.path, file)
          }
        }
        return patches.flatMap((file) => {
          const parsed = previous.get(file.path)
          return parsed ? [parsed] : []
        })
      },
    }),
    stashes: queryOptions({
      queryKey: [
        "coding",
        "stashes",
        workspaceId,
        thread.worktree.project_id,
        thread.worktree.agent_name,
        thread.worktree.id,
      ],
      queryFn: async ({ signal }) =>
        (await runWorkspaceGit(workspaceId, thread.worktree.id, { operation: "stashes" }, signal))
          .stashes ?? [],
      enabled: visible && stashPicker,
      refetchInterval: visible && stashPicker ? 5000 : false,
    }),
  }
}

// T3's action priority, under the MIT notice in git-actions.tsx.
export function gitQuickAction(status: CodingGitResult | undefined, hasPR: boolean) {
  if (!status) return { label: "Commit", hint: "Git status is unavailable." }
  if (!status.branch)
    return {
      label: "Commit",
      hint: "Create a branch before pushing or opening a pull request.",
    }
  const isDefault = status.branch === status.default_branch
  if (status.files.length)
    return hasPR || isDefault
      ? { label: "Commit & push", action: "commit_push" as const }
      : { label: "Commit, push & PR", action: "commit_push_pr" as const }
  if (!status.remote_head) {
    if (!status.ahead)
      return hasPR
        ? { label: "View PR", action: "view_pr" as const }
        : { label: "Push", hint: "No local commits to push." }
    return hasPR || isDefault
      ? { label: "Push", action: isDefault ? ("commit_push" as const) : ("push" as const) }
      : { label: "Push & create PR", action: "create_pr" as const }
  }
  if (status.ahead && status.behind)
    return {
      label: "Sync ref",
      hint: "Branch has diverged from upstream. Rebase/merge first.",
    }
  if (status.behind) return { label: "Pull", action: "pull" as const }
  if (status.ahead)
    return hasPR || isDefault
      ? { label: "Push", action: isDefault ? ("commit_push" as const) : ("push" as const) }
      : { label: "Push & create PR", action: "create_pr" as const }
  if (hasPR) return { label: "View PR", action: "view_pr" as const }
  if (status.ahead_of_default && !isDefault)
    return { label: "Create PR", action: "create_pr" as const }
  return { label: "Commit", hint: "Branch is up to date. No action needed." }
}

export function codingOperationOptions(workspaceId: string, userId: string | undefined) {
  return queryOptions({
    queryKey: ["coding", "operations", workspaceId, userId],
    enabled: !!userId,
    queryFn: async () => {
      const result = await listCodingOperations({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
      })
      if (result.error) throw new Error(result.error.message)
      return result.data
    },
  })
}

export async function startWorkspaceOperation(workspaceId: string, body: CodingOperationRequest) {
  const result = await startCodingOperation({
    baseUrl: await getGatewayBaseURL(),
    headers: { "X-AgentZ-Workspace-ID": workspaceId },
    body,
  })
  if (result.error) throw new Error(result.error.message)
  return result.data
}

export function cacheWorkspaceOperation(
  client: QueryClient,
  workspaceId: string,
  userId: string | undefined,
  operation: Awaited<ReturnType<typeof startWorkspaceOperation>>
) {
  client.setQueryData(codingOperationOptions(workspaceId, userId).queryKey, (current) => [
    operation,
    ...(current ?? []).filter((item) => item.id !== operation.id),
  ])
}
