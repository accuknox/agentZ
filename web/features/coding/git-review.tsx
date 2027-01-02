import { LegendList } from "@legendapp/list/react"
import { CodeView, WorkerPoolContext } from "@pierre/diffs/react"
import { DEFAULT_THEMES } from "@pierre/diffs"
import {
  ArchiveRestore,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  ExternalLink,
  FileCode2,
  GitMerge,
  RefreshCw,
  Search,
  Trash2,
  CircleAlert,
} from "lucide-react"
import type { ReactNode } from "react"
import { toast } from "sonner"
import { InlineArrow } from "@/components/inline-arrow"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Alert, AlertTitle, AlertDescription } from "@/components/ui/alert"
import { Empty, EmptyHeader, EmptyMedia, EmptyTitle, EmptyDescription } from "@/components/ui/empty"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { Spinner } from "@/components/ui/spinner"
import { cn } from "@/lib/utils"
import { type GitState } from "./use-git-changes"

export function GitReview({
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
}: GitState["review"]) {
  return (
    <div className="flex min-h-0 flex-1 max-md:flex-col">
      <div
        className={cn(
          "flex min-h-0 flex-col",
          expanded
            ? "w-64 shrink-0 border-r max-md:w-full max-md:border-r-0 max-md:border-b"
            : "flex-1",
          expanded && "max-md:h-56",
          !showSidebar && "hidden"
        )}
      >
        <div className="relative m-3">
          <Search className="pointer-events-none absolute top-2 left-2 size-4 text-muted-foreground" />
          <Input
            aria-label="Filter changed files"
            placeholder="Filter files..."
            value={filter}
            onChange={(event) => setFilter(event.target.value)}
            className="pl-8"
          />
        </div>
        <div className="min-h-0 flex-1">
          {stash ? (
            <LegendList
              data={parsed.filter((file) => file.path.toLowerCase().includes(filter.toLowerCase()))}
              keyExtractor={(file) => file.path}
              estimatedItemSize={32}
              style={{ height: "100%" }}
              renderItem={({ item }) => (
                <Button
                  variant="ghost"
                  className={cn(
                    "h-8 w-full justify-start rounded-none px-3",
                    selectedDiff?.path === item.path && "bg-accent"
                  )}
                  onClick={() => reveal(item.path)}
                  title={item.path}
                >
                  <FileCode2 className="text-muted-foreground" />
                  <span className="truncate">{item.path}</span>
                </Button>
              )}
            />
          ) : files.length ? (
            <LegendList
              data={files}
              extraData={{
                selected: selectedDiff?.path,
                collapsed,
                expanded,
                // Cached rows must replace handlers when the checkout changes.
                head: data.head,
                revision: data.revision,
                comparison,
                stagingDisabled,
                staging,
                parsed,
              }}
              keyExtractor={(file) => file.path}
              estimatedItemSize={32}
              style={{ height: "100%" }}
              renderItem={({ item: file }) => {
                const staged = !file.conflict && file.index !== " " && file.index !== "?"
                const operation =
                  staged && (comparison === "staged" || file.worktree === " ") ? "unstage" : "stage"
                const pending = staging?.paths?.includes(file.path) ? staging : undefined
                let checked: boolean | "indeterminate" = staged && comparison !== "unstaged"
                if (checked && comparison === "all" && file.worktree !== " ") {
                  checked = "indeterminate"
                }
                if (pending && pending.hunk === undefined) checked = pending.operation === "stage"
                let marker = file.worktree.trim() || file.index
                let markerColor = "text-muted-foreground"
                if (file.index === "?" || file.index === "A")
                  markerColor = "text-success-foreground"
                if (file.index === "?") marker = "U"
                if (file.conflict) {
                  marker = "!"
                  markerColor = "text-warning-foreground"
                }
                const fileButton = (
                  <button
                    className="flex min-w-0 flex-1 items-center gap-2 self-stretch text-left text-sm focus-visible:outline-ring"
                    title={file.previous_path ? undefined : file.path}
                    onClick={() => {
                      if (file.conflict)
                        previewFile(thread.worktree.agent_name, {
                          name: file.path.split("/").at(-1) ?? file.path,
                          path: `${thread.worktree.directory.slice("/home/agentz/".length)}/${file.path}`,
                        })
                      else {
                        setStash(undefined)
                        reveal(file.path)
                      }
                    }}
                  >
                    {pending ? (
                      <Spinner
                        className="size-3.5 shrink-0"
                        aria-label={`${pending.operation === "stage" ? "Staging" : "Unstaging"} ${file.path}`}
                      />
                    ) : file.conflict ? (
                      <GitMerge className="size-3.5 shrink-0 text-warning-foreground" />
                    ) : (
                      <FileCode2 className="size-3.5 shrink-0 text-muted-foreground" />
                    )}
                    <span className="truncate">{file.path}</span>
                    <span className={cn("ml-auto font-mono text-xs", markerColor)}>{marker}</span>
                  </button>
                )
                return (
                  <div
                    aria-busy={!!pending}
                    className={cn(
                      "group flex h-8 items-center gap-2 px-3",
                      selectedDiff?.path === file.path ? "bg-accent" : "hover:bg-muted/50"
                    )}
                  >
                    <Checkbox
                      className="after:-inset-x-1"
                      aria-label={`${operation === "unstage" ? "Unstage" : "Stage"} ${file.path}`}
                      aria-busy={!!pending}
                      disabled={stagingDisabled}
                      checked={checked}
                      onCheckedChange={() => {
                        stage(
                          operation,
                          operation === "unstage" && file.previous_path
                            ? [file.path, file.previous_path]
                            : [file.path]
                        )
                      }}
                    />
                    {file.previous_path ? (
                      <Tooltip>
                        <TooltipTrigger asChild>{fileButton}</TooltipTrigger>
                        <TooltipContent aria-label={`${file.previous_path} to ${file.path}`}>
                          <span className="min-w-0 wrap-anywhere">
                            {file.previous_path} <InlineArrow /> {file.path}
                          </span>
                        </TooltipContent>
                      </Tooltip>
                    ) : (
                      fileButton
                    )}
                  </div>
                )
              }}
            />
          ) : (
            <Empty>
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <Check />
                </EmptyMedia>
                <EmptyTitle>{filter ? "No matching files" : "No changes"}</EmptyTitle>
              </EmptyHeader>
            </Empty>
          )}
        </div>
      </div>
      {expanded ? (
        <div
          ref={reviewElement}
          className="flex min-h-0 min-w-0 flex-1 flex-col"
          aria-label="Git review"
        >
          {stash ? (
            <div className="flex items-center gap-2 border-b px-3 py-2">
              <span className="flex-1 text-xs text-muted-foreground">
                Saved {new Date(stash.created_at).toLocaleString()}
              </span>
              <Button
                size="sm"
                variant="outline"
                disabled={busy}
                onClick={() => setStashAction("stash_apply")}
              >
                <ArchiveRestore /> Apply
              </Button>
              <Button
                size="sm"
                variant="outline"
                disabled={busy}
                onClick={() => setStashAction("stash_pop")}
              >
                Pop
              </Button>
              <Button
                size="icon-sm"
                variant="ghost"
                aria-label="Drop stash"
                disabled={busy}
                onClick={() => setStashAction("stash_drop")}
              >
                <Trash2 />
              </Button>
            </div>
          ) : null}
          {review.error || workerError ? (
            <Alert variant="destructive">
              <CircleAlert aria-hidden="true" />
              <AlertTitle>Could not load comparison</AlertTitle>
              <AlertDescription>{review.error?.message ?? workerError}</AlertDescription>
              {review.error ? (
                <Button
                  variant="outline"
                  size="sm"
                  disabled={review.isFetching}
                  onClick={() => void review.refetch()}
                >
                  <RefreshCw data-icon="inline-start" /> Retry
                </Button>
              ) : null}
            </Alert>
          ) : null}
          {pool && parsed.length ? (
            <WorkerPoolContext.Provider value={pool}>
              <CodeView
                ref={viewer}
                items={items}
                className="git-review min-h-0 flex-1 overflow-auto px-3"
                options={{
                  theme: DEFAULT_THEMES,
                  themeType: resolvedTheme === "dark" ? "dark" : "light",
                  diffStyle: split && reviewWidth >= 800 ? "split" : "unified",
                  overflow: wrap ? "wrap" : "scroll",
                  unsafeCSS:
                    "[data-code] { scrollbar-width: var(--diffs-scrollbar-width, revert-layer) }",
                  tokenizeMaxLength: 10_000,
                  tokenizeMaxLineLength: 1000,
                  lineDiffType: "word",
                  stickyHeaders: true,
                  layout: { paddingTop: 12, paddingBottom: 12, gap: 16 },
                  itemMetrics: { diffHeaderHeight: 44 },
                  diffIndicators: "classic",
                  hunkSeparators: "metadata",
                  enableLineSelection: true,
                  onLineClick: (line, context) => {
                    if (context.type !== "diff" || line.type !== "diff-line") return
                    setSelected(context.item.id)
                    const index = context.item.fileDiff.hunks.findIndex((hunk) => {
                      const start =
                        line.annotationSide === "deletions"
                          ? hunk.deletionStart
                          : hunk.additionStart
                      const count =
                        line.annotationSide === "deletions"
                          ? hunk.deletionCount
                          : hunk.additionCount
                      return line.lineNumber >= start && line.lineNumber < start + count
                    })
                    if (index >= 0) setHunk(index)
                  },
                }}
                renderCustomHeader={(item) => {
                  let summary: ReactNode = null
                  if (item.type === "diff" && item.fileDiff.hunks.length > 0) {
                    summary = (
                      <span className="text-xs text-muted-foreground tabular-nums">
                        <span className="text-success-foreground">
                          +{item.fileDiff.hunks.reduce((sum, hunk) => sum + hunk.additionLines, 0)}
                        </span>{" "}
                        <span className="text-destructive">
                          -{item.fileDiff.hunks.reduce((sum, hunk) => sum + hunk.deletionLines, 0)}
                        </span>
                      </span>
                    )
                  }
                  if (item.type === "diff" && item.fileDiff.hunks.length === 0) {
                    let change: ReactNode = "Empty file"
                    if (item.fileDiff.prevMode) {
                      change = (
                        <>
                          {item.fileDiff.prevMode} <InlineArrow /> {item.fileDiff.mode}
                        </>
                      )
                    }
                    if (item.fileDiff.type === "rename-pure") change = "Renamed"
                    if (parsed.find((file) => file.path === item.id)?.binary) change = "Binary file"
                    summary = <span className="text-xs text-muted-foreground">{change}</span>
                  }
                  return (
                    <div
                      data-collapsed={collapsed.has(item.id)}
                      className="flex h-11 items-center gap-2 border-b border-border bg-muted/50 px-3 text-sm data-[collapsed=true]:border-b-0"
                    >
                      <Button
                        size="icon-xs"
                        variant="ghost"
                        aria-label={`${collapsed.has(item.id) ? "Expand" : "Collapse"} ${item.id}`}
                        onClick={() =>
                          setCollapsed((value) => {
                            const next = new Set(value)
                            if (next.has(item.id)) next.delete(item.id)
                            else next.add(item.id)
                            return next
                          })
                        }
                      >
                        {collapsed.has(item.id) ? <ChevronRight /> : <ChevronDown />}
                      </Button>
                      <button
                        className="min-w-0 flex-1 truncate text-left font-mono"
                        title={item.id}
                        onClick={() => reveal(item.id)}
                      >
                        {item.id}
                      </button>
                      <Button
                        variant="ghost"
                        size="icon-xs"
                        aria-label={`Copy path ${item.id}`}
                        onClick={() =>
                          void navigator.clipboard.writeText(item.id).then(
                            () => toast.success("File path copied"),
                            () => toast.error("Could not copy file path")
                          )
                        }
                      >
                        <Copy />
                      </Button>
                      {summary}
                      {!stash && item.type === "diff" && item.fileDiff.type !== "deleted" ? (
                        <Button
                          size="icon-xs"
                          variant="ghost"
                          aria-label={`Open ${item.id}`}
                          onClick={() =>
                            previewFile(thread.worktree.agent_name, {
                              name: item.id.split("/").at(-1) ?? item.id,
                              path: `${thread.worktree.directory.slice("/home/agentz/".length)}/${item.id}`,
                            })
                          }
                        >
                          <ExternalLink />
                        </Button>
                      ) : null}
                    </div>
                  )
                }}
              />
            </WorkerPoolContext.Provider>
          ) : !review.error && !workerError ? (
            <Empty>
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  {review.isPending || (!pool && !workerError) ? <Spinner /> : <Check />}
                </EmptyMedia>
                <EmptyTitle>
                  {review.isPending || (!pool && !workerError)
                    ? "Preparing review"
                    : "No changes in this comparison"}
                </EmptyTitle>
                <EmptyDescription>
                  {review.isPending
                    ? "The file list stays available while changes load."
                    : "Select another comparison or continue in the workspace."}
                </EmptyDescription>
              </EmptyHeader>
            </Empty>
          ) : null}
        </div>
      ) : null}
    </div>
  )
}
