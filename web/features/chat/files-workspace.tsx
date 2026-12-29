"use client"

import { UnsupportedReason, useUnsupported } from "@/components/cluster-features"
import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import { queryOptions, useIsFetching, useQuery, useQueryClient } from "@tanstack/react-query"
import { FilePlus2, FolderPlus, RefreshCw, Search, X, CircleAlert, Info } from "lucide-react"
import { useReducedMotion } from "@/hooks/use-media-query"
import { FileTree } from "@/components/ai-elements/file-tree"
import { type FileTab, useFileWorkspace } from "./file-workspace-store"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { createAgentOpencodeClient } from "@/lib/opencode/client"
import { cn } from "@/lib/utils"
import { type Confirmation, FileTabs } from "./file-tabs"
import {
  type EntryAction,
  agentFilesQueryOptions,
  agentFileSearchQueryOptions,
} from "./file-queries"
import { fileDragType, DirectoryTree, FileTypeIcon } from "./directory-tree"
import { useFileMutations } from "./use-file-mutations"
import { EntryDialog } from "./entry-dialog"

type FilesWorkspaceProps = {
  agentName: string
  editorOpen: boolean
  onEditorOpenChange: (open: boolean) => void
  sessionId?: string
  workspaceId: string
}

export function FilesWorkspace({
  agentName,
  editorOpen,
  onEditorOpenChange,
  sessionId,
  workspaceId,
}: FilesWorkspaceProps): React.JSX.Element {
  const [width, setWidth] = React.useState(480)
  const reducedMotion = useReducedMotion()
  const workspace = React.useRef<HTMLDivElement>(null)
  const explorerWidth = editorOpen ? (width >= 700 ? 240 : 0) : width

  React.useEffect(() => {
    const element = workspace.current
    if (!element) return
    const observer = new ResizeObserver(([entry]) => {
      if (entry && entry.contentRect.width > 0) setWidth(entry.contentRect.width)
    })
    observer.observe(element)
    return () => observer.disconnect()
  }, [])

  const rootQuery = useQuery(
    queryOptions({
      queryFn: async ({ signal }) => {
        const client = await createAgentOpencodeClient(agentName, workspaceId)
        if (sessionId) {
          const session = await client.session.get({ sessionID: sessionId }, { signal })
          return session.location.directory
        }

        const location = await client.location.get({}, { signal })
        return location.directory
      },
      queryKey: ["agent-workspace-root", workspaceId, agentName, sessionId ?? "new"],
      retry: 2,
      staleTime: 60_000,
    })
  )

  let content: React.ReactNode
  if (rootQuery.isPending) {
    content = (
      <div
        aria-live="polite"
        className="flex h-full items-center justify-center gap-2 text-sm text-muted-foreground"
        role="status"
      >
        <Spinner /> Loading workspace...
      </div>
    )
  } else if (rootQuery.isError) {
    content = (
      <div className="flex h-full items-center justify-center">
        <Alert className="px-6" variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertTitle>Files unavailable</AlertTitle>
          <AlertDescription className="mt-1">
            <UnsupportedReason feature="Interactive">
              The agent workspace could not be reached.
            </UnsupportedReason>
          </AlertDescription>
          <Button className="mt-3" onClick={() => void rootQuery.refetch()} size="sm">
            <RefreshCw /> Retry
          </Button>
        </Alert>
      </div>
    )
  } else {
    content = (
      <WorkspaceBody
        agentName={agentName}
        editorOpen={editorOpen}
        explorerWidth={explorerWidth}
        onEditorOpenChange={onEditorOpenChange}
        reducedMotion={reducedMotion}
        root={rootQuery.data}
        workspaceWidth={width}
        workspaceId={workspaceId}
      />
    )
  }

  return (
    <div ref={workspace} className="relative h-full min-h-0 w-full overflow-hidden bg-background">
      {content}
    </div>
  )
}

function WorkspaceBody({
  agentName,
  editorOpen,
  explorerWidth,
  onEditorOpenChange,
  reducedMotion,
  root,
  workspaceWidth,
  workspaceId,
}: {
  agentName: string
  editorOpen: boolean
  explorerWidth: number
  onEditorOpenChange: (open: boolean) => void
  reducedMotion: boolean
  root: string
  workspaceWidth: number
  workspaceId: string
}) {
  const queryClient = useQueryClient()
  const workspaceKey = `${workspaceId}:${agentName}:${root}`
  const rootPath = root === "/home/agentz" ? "." : root.slice("/home/agentz/".length)
  const editorWidth = workspaceWidth - explorerWidth
  const [search, setSearch] = React.useState("")
  const [searchQuery, setSearchQuery] = React.useState("")
  React.useEffect(() => {
    const timer = window.setTimeout(() => setSearchQuery(search.trim()), 200)
    return () => window.clearTimeout(timer)
  }, [search])
  const searchOptions = agentFileSearchQueryOptions(agentName, workspaceId, root, searchQuery)
  const searchQueryKey = searchOptions.queryKey.slice(0, 3)
  const results = useQuery(searchOptions)
  const filesQueryKey = agentFilesQueryOptions(
    agentName,
    workspaceId,
    root,
    rootPath
  ).queryKey.slice(0, 3)
  const filesFetching = useIsFetching({ queryKey: filesQueryKey }) > 0 || results.isFetching
  const { closeRoot, openTab, pendingPreview, resolvePreview, roots } = useFileWorkspace()
  const rootState = roots[workspaceKey]
  const [action, setAction] = React.useState<EntryAction | null>(null)
  const [confirmation, setConfirmation] = React.useState<Confirmation | null>(null)
  const { drafts, setDrafts, movePending, moveOperation, moveFile, applyChange } = useFileMutations(
    {
      agentName,
      workspaceId,
      workspaceKey,
      root,
      searchQueryKey,
    }
  )

  const unsupported = useUnsupported("AgentFiles")
  const locked = movePending || unsupported !== undefined

  const dirty = Object.values(drafts).some((draft) => draft.dirty)
  const selected = rootState?.selected ?? null

  const openFile = React.useCallback(
    (tab: FileTab) => {
      openTab(workspaceKey, tab)
      onEditorOpenChange(true)
    },
    [onEditorOpenChange, openTab, workspaceKey]
  )
  React.useEffect(() => {
    if (pendingPreview?.agent !== agentName) return
    openFile(pendingPreview.tab)
    resolvePreview(agentName)
  }, [agentName, openFile, pendingPreview, resolvePreview])

  React.useEffect(
    () => () => {
      closeRoot(workspaceKey)
    },
    [closeRoot, workspaceKey]
  )

  React.useEffect(() => {
    if (!dirty) return

    const guardLink = (event: MouseEvent) => {
      if (
        event.defaultPrevented ||
        event.button !== 0 ||
        event.metaKey ||
        event.ctrlKey ||
        event.shiftKey ||
        event.altKey ||
        !(event.target instanceof Element)
      )
        return
      const link = event.target.closest("a")
      if (!link || link.download || link.target === "_blank" || link.href === window.location.href)
        return
      event.preventDefault()
      event.stopImmediatePropagation()
      const href = link.href
      setConfirmation({
        description: "Your unsaved file changes will be discarded.",
        label: "Leave page",
        onConfirm: () => window.location.assign(href),
        title: "Leave this page?",
      })
    }
    document.addEventListener("click", guardLink, true)
    const guardUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault()
      event.returnValue = ""
    }
    window.addEventListener("beforeunload", guardUnload)

    return () => {
      document.removeEventListener("click", guardLink, true)
      window.removeEventListener("beforeunload", guardUnload)
    }
  }, [dirty])

  let searchResults: React.ReactNode
  if (results.isFetching || search.trim() !== searchQuery)
    searchResults = (
      <div role="status" className="flex items-center gap-2 p-3 text-xs text-muted-foreground">
        <Spinner /> Searching files...
      </div>
    )
  else if (results.error)
    searchResults = (
      <Alert variant="destructive" className="p-3">
        <CircleAlert aria-hidden="true" />
        <AlertDescription>Could not search files.</AlertDescription>
        <Button variant="ghost" size="sm" onClick={() => void results.refetch()}>
          Retry
        </Button>
      </Alert>
    )
  else if (results.data?.length === 0)
    searchResults = <p className="p-3 text-xs text-muted-foreground">No matching files.</p>
  else
    searchResults = results.data?.map((path) => (
      <button
        key={path}
        className="flex w-full items-center gap-2 rounded px-2 py-1.5 text-left text-xs hover:bg-accent"
        onClick={() =>
          openFile({
            name: path.slice(path.lastIndexOf("/") + 1),
            path: rootPath === "." ? path : `${rootPath}/${path}`,
          })
        }
      >
        <FileTypeIcon name={path} />
        <span className="truncate" title={path}>
          {path}
        </span>
      </button>
    ))

  return (
    <div className="relative flex h-full min-h-0">
      {editorOpen ? (
        <FileTabs
          agentName={agentName}
          workspaceId={workspaceId}
          workspaceKey={workspaceKey}
          explorerWidth={explorerWidth}
          editorWidth={editorWidth}
          onEditorOpenChange={onEditorOpenChange}
          drafts={drafts}
          setDrafts={setDrafts}
          setConfirmation={setConfirmation}
          reducedMotion={reducedMotion}
        />
      ) : null}

      <section
        className={cn(
          "ml-auto min-h-0 shrink-0 flex-col",
          explorerWidth === 0 ? "hidden" : "flex",
          editorOpen && "border-l"
        )}
        style={{ width: explorerWidth }}
      >
        <div className="flex h-9 shrink-0 items-center gap-1 px-2">
          <span className="min-w-0 flex-1 truncate text-sm font-medium">Explorer</span>
          <Tooltip>
            <TooltipTrigger asChild>
              <Button
                aria-label="New file"
                disabled={locked}
                onClick={() => setAction({ kind: "file", parent: rootPath })}
                size="icon-sm"
                variant="ghost"
              >
                <FilePlus2 />
              </Button>
            </TooltipTrigger>
            <TooltipContent>New file</TooltipContent>
          </Tooltip>
          <Tooltip>
            <TooltipTrigger asChild>
              <Button
                aria-label="New folder"
                disabled={locked}
                onClick={() => setAction({ kind: "directory", parent: rootPath })}
                size="icon-sm"
                variant="ghost"
              >
                <FolderPlus />
              </Button>
            </TooltipTrigger>
            <TooltipContent>New folder</TooltipContent>
          </Tooltip>
          <LoadingButton
            pending={filesFetching}
            aria-label={filesFetching ? "Refreshing files" : "Refresh files"}
            onClick={() =>
              void Promise.all([
                queryClient.invalidateQueries({ queryKey: filesQueryKey }),
                queryClient.invalidateQueries({ queryKey: searchQueryKey }),
              ])
            }
            size="icon-sm"
            variant="ghost"
          >
            <RefreshCw />
          </LoadingButton>
        </div>
        {unsupported ? (
          <Alert variant="info" className="shrink-0 rounded-none border-x-0 px-3 py-2">
            <Info aria-hidden="true" />
            <AlertDescription>{unsupported} You can still browse files.</AlertDescription>
          </Alert>
        ) : null}
        {moveOperation ? (
          <div
            aria-live="polite"
            className="flex items-center gap-2 border-t bg-muted/50 px-3 py-2 text-xs text-muted-foreground"
            role="status"
          >
            <Spinner aria-hidden="true" className="size-3" />
            <span className="truncate">
              Moving {moveOperation.path.slice(moveOperation.path.lastIndexOf("/") + 1)} to{" "}
              {moveOperation.directory === "."
                ? "workspace root"
                : moveOperation.directory.slice(moveOperation.directory.lastIndexOf("/") + 1)}
              ...
            </span>
          </div>
        ) : null}
        <div className="relative h-10 shrink-0 border-b px-2">
          <Search className="pointer-events-none absolute top-2.5 left-4.5 size-3.5 text-muted-foreground" />
          <Input
            aria-label="Find a file"
            placeholder="Find a file..."
            value={search}
            onChange={(event) => setSearch(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Escape") setSearch("")
            }}
            className="h-8 pr-7 pl-8 text-xs"
          />
          {search ? (
            <Button
              aria-label="Clear file search"
              size="icon-xs"
              variant="ghost"
              className="absolute top-1 right-3"
              onClick={() => setSearch("")}
            >
              <X />
            </Button>
          ) : null}
        </div>
        <div className="min-h-0 flex-1 overflow-auto px-1 py-1">
          {search.trim() ? (
            <div aria-label="File search results">
              {searchResults}
              {results.data?.length === 100 ? (
                <p className="p-3 text-xs text-muted-foreground">
                  First 100 matches. Refine your search to find more.
                </p>
              ) : null}
            </div>
          ) : (
            <FileTree
              aria-busy={movePending}
              className="rounded-none border-0 bg-transparent"
              onDragOver={(event) => {
                if (locked || !event.dataTransfer.types.includes(fileDragType)) return
                event.preventDefault()
                event.dataTransfer.dropEffect = "move"
              }}
              onDrop={(event) => {
                event.preventDefault()
                if (locked) return
                moveFile(event.dataTransfer.getData(fileDragType), rootPath)
              }}
              onSelect={(path) => openFile({ name: path.slice(path.lastIndexOf("/") + 1), path })}
              selectedPath={selected ?? undefined}
            >
              <DirectoryTree
                agentName={agentName}
                moveOperation={moveOperation}
                onAction={setAction}
                onMove={moveFile}
                path={rootPath}
                root={root}
                workspaceId={workspaceId}
              />
            </FileTree>
          )}
        </div>
      </section>

      {action ? (
        <EntryDialog
          action={action}
          agentName={agentName}
          key={
            "entry" in action
              ? `${action.kind}:${action.entry.path}`
              : `${action.kind}:${action.parent}`
          }
          onClose={() => setAction(null)}
          onDelete={applyChange}
          onRename={applyChange}
          onOpen={(path) => openFile({ name: path.slice(path.lastIndexOf("/") + 1), path })}
          root={root}
          workspaceId={workspaceId}
        />
      ) : null}
      <Dialog open={confirmation !== null} onOpenChange={(open) => !open && setConfirmation(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{confirmation?.title}</DialogTitle>
            <DialogDescription>{confirmation?.description}</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button onClick={() => setConfirmation(null)} variant="outline">
              Cancel
            </Button>
            <Button
              data-dialog-submit
              onClick={() => {
                confirmation?.onConfirm()
                setConfirmation(null)
              }}
              variant="destructive"
            >
              {confirmation?.label}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
