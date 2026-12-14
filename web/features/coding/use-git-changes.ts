import { useForm, useWatch } from "react-hook-form"
import { zodResolver } from "@hookform/resolvers/zod"
import { z } from "zod"
import { zCodingOperationRequest } from "@/lib/gateway/client/zod.gen"
import { useEffect, useMemo, useRef, useState } from "react"
import {
  useIsMutating,
  useMutation,
  useQuery,
  useQueryClient,
  type UseQueryResult,
} from "@tanstack/react-query"
import { type CodeViewHandle } from "@pierre/diffs/react"
import { DEFAULT_THEMES, type CodeViewDiffItem, type CodeViewScrollTarget } from "@pierre/diffs"
import { WorkerPoolManager } from "@pierre/diffs/worker"
import { useTheme } from "next-themes"
import { toast } from "sonner"
import { useIsMobile } from "@/hooks/use-media-query"
import { useFileWorkspace } from "@/features/chat/file-workspace-store"
import {
  suggestCodingText,
  type CodingGitComparison,
  type CodingGitRequest,
  type CodingOperationRequest,
  refreshCodingRepository,
  type CodingGitResult,
  type CodingGitStash,
  type CodingThread,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { authClient } from "@/lib/auth-client"
import {
  codingOperationOptions,
  gitQueries,
  runWorkspaceGit,
  startWorkspaceOperation,
  cacheWorkspaceOperation,
} from "@/lib/coding/review"

export type GitChangesProps = {
  thread: CodingThread
  workspaceId: string
  status: UseQueryResult<CodingGitResult>
  visible: boolean
  expanded: boolean
  onExpand: () => void
}

export const comparisons = [
  { value: "all", label: "All changes" },
  { value: "unstaged", label: "Unstaged" },
  { value: "staged", label: "Staged" },
] satisfies { value: CodingGitComparison; label: string }[]

export function wrapCommitDescription(text: string) {
  return text
    .split("\n")
    .flatMap((line) => {
      const lines: string[] = []
      while (line.length > 80) {
        const space = line.lastIndexOf(" ", 80)
        const end = space > 0 ? space : 80
        lines.push(line.slice(0, end))
        line = line.slice(end + (space > 0 ? 1 : 0))
      }
      lines.push(line)
      return lines
    })
    .join("\n")
}

const commitFormSchema = z
  .object({
    message: z.string().trim().min(1, "Enter a commit message."),
    description: z.string(),
  })
  .superRefine((values, ctx) => {
    const message = `${values.message}\n\n${values.description}`.trim()
    if (!zCodingOperationRequest.shape.message.safeParse(message).success)
      ctx.addIssue({
        code: "custom",
        path: ["description"],
        message: "Keep the message and description within 20,000 characters combined.",
      })
  })

export function useGitChanges({
  thread,
  workspaceId,
  status,
  visible,
  expanded,
  onExpand,
}: GitChangesProps) {
  const { refetch: refreshStatus } = status
  useEffect(() => {
    if (visible) void refreshStatus()
  }, [visible, refreshStatus])

  const queryClient = useQueryClient()
  const { data: actor } = authClient.useSession()
  const mutationKey = ["coding", "git", workspaceId, thread.worktree.id]
  const operations = useQuery(codingOperationOptions(workspaceId, actor?.user.id))
  const busy =
    useIsMutating({ mutationKey }) > 0 ||
    operations.data?.some(
      (operation) =>
        operation.project_id === thread.worktree.project_id &&
        (operation.state === "queued" || operation.state === "running")
    ) === true
  const mobile = useIsMobile()
  const [composerOpen, setComposerOpen] = useState(false)
  const [sidebarOpen, setSidebarOpen] = useState<boolean>()
  const showSidebar = !expanded || (sidebarOpen ?? !mobile)
  const { resolvedTheme } = useTheme()
  const { previewFile } = useFileWorkspace()
  const [comparison, setComparison] = useState<CodingGitComparison>("all")
  const [filter, setFilter] = useState("")
  const [selected, setSelected] = useState<string>()
  const [hunk, setHunk] = useState(0)
  const [split, setSplit] = useState(false)
  const [wrap, setWrap] = useState(false)
  const commitForm = useForm<z.infer<typeof commitFormSchema>>({
    defaultValues: { message: "", description: "" },
    resolver: zodResolver(commitFormSchema),
  })
  const [message, description] = useWatch({
    control: commitForm.control,
    name: ["message", "description"],
  })
  const commitMessage = `${message.trim()}\n\n${description}`.trim()
  const subjectHighlight = useRef<HTMLDivElement>(null)
  const subjectInput = useRef<HTMLInputElement>(null)
  const [stashPicker, setStashPicker] = useState(false)
  const [stashFilter, setStashFilter] = useState("")
  const [stash, setStash] = useState<CodingGitStash>()
  const [stashAction, setStashAction] = useState<
    "stash_create" | "stash_apply" | "stash_pop" | "stash_drop"
  >()
  const [stashMessage, setStashMessage] = useState("")
  const [stashScope, setStashScope] = useState<CodingGitComparison>("all")
  const [restoreIndex, setRestoreIndex] = useState(false)
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set())
  const [pool, setPool] = useState<WorkerPoolManager>()
  const [workerError, setWorkerError] = useState<string>()
  const [reviewWidth, setReviewWidth] = useState(0)
  const reviewElement = useRef<HTMLDivElement>(null)
  const viewer = useRef<CodeViewHandle<undefined, undefined>>(null)
  const lastRevision = useRef<string>(undefined)
  const pendingReveal = useRef<CodeViewScrollTarget>(undefined)
  const data = status.data
  const branch = data?.branch ?? ""

  useEffect(() => {
    const manager = new WorkerPoolManager(
      {
        workerFactory: () =>
          new Worker(new URL("@pierre/diffs/worker/worker.js", import.meta.url), {
            type: "module",
          }),
        poolSize: 2,
        totalASTLRUCacheSize: 12,
      },
      {
        theme: DEFAULT_THEMES,
        langs: ["text"],
        lineDiffType: "word",
        maxLineDiffLength: 1000,
        tokenizeMaxLineLength: 1000,
      }
    )
    let active = true
    void manager
      .initialize()
      .then(() => {
        if (active) setPool(manager)
      })
      .catch((error: Error) => {
        if (active) setWorkerError(error.message)
      })
    return () => {
      active = false
      manager.terminate()
    }
  }, [])

  useEffect(() => {
    const element = reviewElement.current
    if (!element) return
    const observer = new ResizeObserver((entries) => {
      for (const entry of entries) setReviewWidth(entry.contentRect.width)
    })
    observer.observe(element)
    return () => observer.disconnect()
  }, [expanded])

  const queries = gitQueries(
    { thread, workspaceId, visible, expanded },
    comparison,
    stash,
    stashPicker
  )
  const review = useQuery(queries.review)

  useEffect(() => {
    if (!data || stash) return
    if (lastRevision.current !== undefined && lastRevision.current !== data.revision) {
      void queryClient.invalidateQueries(
        { queryKey: queries.review.queryKey.slice(0, 4) },
        { cancelRefetch: false }
      )
    }
    lastRevision.current = data.revision
  }, [data, stash, queryClient, queries.review.queryKey])

  const stashes = useQuery(queries.stashes)
  const filteredStashes = stashes.data?.filter((item) =>
    item.message.toLowerCase().includes(stashFilter.toLowerCase())
  )

  async function refreshReview(result?: CodingGitResult) {
    if (result) {
      // A background status request must not overwrite the mutation's result.
      await queryClient.cancelQueries({ queryKey: mutationKey })
      queryClient.setQueriesData({ queryKey: mutationKey }, result)
    } else await status.refetch()
    // Replace pre-mutation diffs. Otherwise, join the status-triggered refresh.
    await Promise.all([
      queryClient.invalidateQueries(
        { queryKey: queries.review.queryKey.slice(0, 4) },
        { cancelRefetch: result !== undefined }
      ),
      queryClient.invalidateQueries({ queryKey: queries.stashes.queryKey.slice(0, 5) }),
    ])
  }

  const mutation = useMutation({
    mutationKey,
    retry: false,
    mutationFn: (body: CodingGitRequest) => runWorkspaceGit(workspaceId, thread.worktree.id, body),
    onSuccess: (_, body) => {
      if (
        body.operation === "stash_create" ||
        body.operation === "stash_apply" ||
        body.operation === "stash_pop" ||
        body.operation === "stash_drop"
      ) {
        setStashAction(undefined)
        setStashMessage("")
        if (body.operation === "stash_pop" || body.operation === "stash_drop") setStash(undefined)
        toast.success(
          {
            stash_create: "Changes stashed",
            stash_apply: "Stash applied and kept",
            stash_pop: "Stash applied and removed",
            stash_drop: "Stash removed",
          }[body.operation]
        )
      }
    },
    onError: (error) => {
      const stale =
        error.message === "checkout changed since review. Refresh before staging" ||
        error.message === "file changed since review. Refresh before staging" ||
        error.message === "checkout changed. Refresh before retrying"
      toast.error(
        stale
          ? "Files changed since your last review. Refreshing now. Review them before trying again."
          : error.message
      )
    },
    // A failed stash apply can still restore files and leave conflicts.
    onSettled: (result) => refreshReview(result),
  })
  const refresh = useMutation({
    mutationKey,
    mutationFn: async () => {
      const response = await refreshCodingRepository({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { projectId: thread.worktree.project_id },
        query: { agent_name: thread.worktree.agent_name },
      })
      if (response.error) throw new Error(response.error.message)
    },
    onError: (error) => toast.error(error.message),
    onSettled: () => refreshReview(),
  })
  const sync = useMutation({
    mutationKey,
    mutationFn: (body: Pick<CodingOperationRequest, "action" | "expected_tree" | "message">) => {
      if (!data) throw new Error("Git status is unavailable")
      return startWorkspaceOperation(workspaceId, {
        id: crypto.randomUUID(),
        agent_name: thread.worktree.agent_name,
        session_id: thread.session_id,
        branch: data.branch,
        expected_head: data.head,
        revision: data.revision,
        ...body,
      })
    },
    onSuccess: (operation) => {
      cacheWorkspaceOperation(queryClient, workspaceId, actor?.user.id, operation)
    },
    onError: (error) => toast.error(error.message),
  })
  const committed = operations.data?.find((operation) => operation.id === sync.data?.id)?.commit
  const [handledCommit, setHandledCommit] = useState<string>()
  if (committed && committed !== handledCommit) {
    setHandledCommit(committed)
    setComposerOpen(false)
  }
  const { reset } = commitForm
  useEffect(() => {
    if (committed) reset({ message: "", description: "" })
  }, [committed, reset])
  const suggestion = useMutation({
    mutationFn: async () => {
      const response = await suggestCodingText({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName: thread.worktree.agent_name, sessionId: thread.session_id },
        body: { purpose: "commit", expected_tree: data?.tree },
      })
      if (response.error) throw new Error(response.error.message)
      return response.data.text
    },
    onSuccess: (text) => {
      const [subject = "", ...body] = text.trim().split(/\r?\n/)
      commitForm.setValue("message", subject, { shouldDirty: true, shouldValidate: true })
      commitForm.setValue("description", wrapCommitDescription(body.join("\n").trim()), {
        shouldDirty: true,
        shouldValidate: true,
      })
    },
    onError: (error) => toast.error(error.message),
  })
  const files = useMemo(
    () =>
      (data?.files ?? [])
        .filter((file) => {
          if (!file.path.toLowerCase().includes(filter.toLowerCase())) return false
          if (file.conflict || comparison === "all") return true
          return comparison === "staged"
            ? file.index !== " " && file.index !== "?"
            : file.worktree !== " "
        })
        .sort((a, b) => (a.conflict === b.conflict ? 0 : a.conflict ? -1 : 1)),
    [data?.files, filter, comparison]
  )
  const stagedFiles =
    data?.files.filter((file) => !file.conflict && file.index !== " " && file.index !== "?") ?? []
  const changes = data?.files.filter((file) => !file.conflict && file.worktree !== " ") ?? []
  const conflicts = data?.files.filter((file) => file.conflict) ?? []
  const parsed = useMemo(() => review.data ?? [], [review.data])
  const selectedDiff = parsed.find((file) => file.path === selected) ?? parsed[0]
  const selectedHunk = selectedDiff?.diff.hunks[Math.min(hunk, selectedDiff.diff.hunks.length - 1)]
  const canStageHunk =
    !stash && comparison !== "all" && selectedDiff?.can_stage_hunks && selectedHunk !== undefined
  const items = useMemo<CodeViewDiffItem[]>(
    () =>
      parsed.map((file) => ({
        type: "diff",
        id: file.path,
        fileDiff: file.diff,
        version: file.version * 2 + (collapsed.has(file.path) ? 1 : 0),
        collapsed: collapsed.has(file.path),
      })),
    [parsed, collapsed]
  )

  function reveal(path: string, index?: number) {
    setSelected(path)
    setHunk(index ?? 0)
    if (mobile) setSidebarOpen(false)
    const file = parsed.find((file) => file.path === path)
    const hunk = index === undefined ? undefined : file?.diff.hunks[index]
    const target: CodeViewScrollTarget = hunk
      ? {
          type: "line",
          id: path,
          lineNumber: hunk.additionCount ? hunk.additionStart : hunk.deletionStart,
          side: hunk.additionCount ? "additions" : "deletions",
          align: "start",
        }
      : { type: "item", id: path, align: "start" }
    if (!expanded || !viewer.current || collapsed.has(path)) {
      pendingReveal.current = target
      setCollapsed((value) => {
        if (!value.has(path)) return value
        const next = new Set(value)
        next.delete(path)
        return next
      })
      if (!expanded) onExpand()
      return
    }
    viewer.current.scrollTo(target)
  }

  useEffect(() => {
    if (!pendingReveal.current || !viewer.current) return
    viewer.current.scrollTo(pendingReveal.current)
    pendingReveal.current = undefined
  }, [pool, items, expanded])

  const stagingDisabled = mutation.isPending || busy || !data || status.isError
  // Whole-file operations use the checkout revision. Hunks also need a current diff.
  const hunkStagingDisabled =
    stagingDisabled ||
    review.isPending ||
    review.isFetching ||
    review.isStale ||
    review.isError ||
    !pool ||
    !!workerError
  const staging =
    mutation.isPending &&
    (mutation.variables.operation === "stage" || mutation.variables.operation === "unstage")
      ? mutation.variables
      : undefined

  function stage(operation: "stage" | "unstage", paths: string[], hunkIndex?: number) {
    if (!data || stagingDisabled || queryClient.isMutating({ mutationKey })) return
    if (hunkIndex !== undefined && hunkStagingDisabled) return
    const revision = hunkIndex === undefined ? data.revision : selectedDiff?.revision
    if (!revision) return
    mutation.mutate({
      operation,
      paths,
      comparison,
      hunk: hunkIndex,
      expected_head: data.head || undefined,
      revision,
    })
  }

  const syncDisabled =
    busy ||
    status.isFetching ||
    status.isError ||
    !branch ||
    !data?.head ||
    data.remote_head === data.head

  function confirmStash() {
    if (!data || !stashAction) return
    mutation.mutate({
      operation: stashAction,
      comparison: stashScope,
      revision: data.revision,
      stash: stash?.oid,
      message: stashMessage || undefined,
      restore_index: restoreIndex,
    })
  }

  if (!data) return
  return {
    data,
    conflicts,
    toolbar: {
      status,
      expanded,
      busy,
      setSidebarOpen,
      showSidebar,
      comparison,
      setComparison,
      setSelected,
      hunk,
      setHunk,
      split,
      setSplit,
      wrap,
      setWrap,
      setStashPicker,
      stash,
      setStash,
      setStashAction,
      data,
      review,
      refresh,
      stagedFiles,
      changes,
      conflicts,
      parsed,
      selectedDiff,
      canStageHunk,
      reveal,
      stagingDisabled,
      hunkStagingDisabled,
      staging,
      stage,
    },
    commit: {
      thread,
      busy,
      composerOpen,
      setComposerOpen,
      commitForm,
      message,
      commitMessage,
      subjectHighlight,
      subjectInput,
      stash,
      data,
      sync,
      suggestion,
      stagedFiles,
      stagingDisabled,
      syncDisabled,
    },
    review: {
      thread,
      expanded,
      busy,
      showSidebar,
      resolvedTheme,
      previewFile,
      comparison,
      filter,
      setFilter,
      setSelected,
      setHunk,
      split,
      wrap,
      stash,
      setStash,
      setStashAction,
      collapsed,
      setCollapsed,
      pool,
      workerError,
      reviewWidth,
      reviewElement,
      viewer,
      data,
      review,
      files,
      parsed,
      selectedDiff,
      items,
      reveal,
      stagingDisabled,
      staging,
      stage,
    },
    stashes: {
      thread,
      onExpand,
      busy,
      setSelected,
      stashPicker,
      setStashPicker,
      stashFilter,
      setStashFilter,
      stash,
      setStash,
      stashAction,
      setStashAction,
      stashMessage,
      setStashMessage,
      stashScope,
      setStashScope,
      restoreIndex,
      setRestoreIndex,
      data,
      stashes,
      filteredStashes,
      conflicts,
      confirmStash,
    },
  }
}
export type GitState = NonNullable<ReturnType<typeof useGitChanges>>
