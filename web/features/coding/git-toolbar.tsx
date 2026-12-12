import { LoadingButton } from "@/components/interior/loading-button"
import {
  Archive,
  ArrowDown,
  ArrowUp,
  ChevronDown,
  Columns2,
  MoreHorizontal,
  PanelLeft,
  Settings2,
  Minus,
  Plus,
  RefreshCw,
  Rows3,
  TextWrap,
  X,
} from "lucide-react"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuCheckboxItem,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { comparisons, type GitState } from "./use-git-changes"

export function GitToolbar({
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
  children,
}: GitState["toolbar"] & { children: React.ReactNode }) {
  return (
    <div className="flex shrink-0 flex-wrap items-center gap-1.5 border-b p-2">
      {expanded ? (
        <Tooltip>
          <TooltipTrigger asChild>
            <Button
              variant="ghost"
              size="icon-sm"
              aria-label="Toggle file sidebar"
              aria-pressed={showSidebar}
              onClick={() => setSidebarOpen(!showSidebar)}
            >
              <PanelLeft />
            </Button>
          </TooltipTrigger>
          <TooltipContent side="bottom" sideOffset={6}>
            Toggle file sidebar
          </TooltipContent>
        </Tooltip>
      ) : null}
      {stash ? (
        <div className="flex min-w-0 items-center gap-2">
          <Archive className="size-4 shrink-0 text-muted-foreground" />
          <span className="max-w-48 truncate text-sm" title={stash.message}>
            {stash.message}
          </span>
          <Tooltip>
            <TooltipTrigger asChild>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label="Close stash review"
                onClick={() => setStash(undefined)}
              >
                <X />
              </Button>
            </TooltipTrigger>
            <TooltipContent side="bottom" sideOffset={6}>
              Close stash review
            </TooltipContent>
          </Tooltip>
        </div>
      ) : (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="outline" size="sm">
              {comparisons.find((item) => item.value === comparison)?.label}
              <ChevronDown data-icon="inline-end" />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent>
            <DropdownMenuGroup>
              <DropdownMenuLabel>Compare changes</DropdownMenuLabel>
              <DropdownMenuRadioGroup value={comparison}>
                {comparisons.map((item) => (
                  <DropdownMenuRadioItem
                    key={item.value}
                    value={item.value}
                    onSelect={() => {
                      setComparison(item.value)
                      setSelected(undefined)
                      setHunk(0)
                    }}
                  >
                    {item.label}
                  </DropdownMenuRadioItem>
                ))}
              </DropdownMenuRadioGroup>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      )}
      <span className="flex-1" />
      <div className="flex items-center gap-1">
        {expanded ? (
          <>
            <Tooltip>
              <TooltipTrigger asChild>
                <span className="inline-flex">
                  <Button
                    size="icon-sm"
                    variant="ghost"
                    aria-label="Previous hunk"
                    disabled={!selectedDiff || (parsed.indexOf(selectedDiff) === 0 && hunk === 0)}
                    onClick={() => {
                      if (!selectedDiff) return
                      if (hunk > 0) reveal(selectedDiff.path, hunk - 1)
                      else {
                        const previous = parsed[parsed.indexOf(selectedDiff) - 1]
                        if (previous)
                          reveal(previous.path, Math.max(0, previous.diff.hunks.length - 1))
                      }
                    }}
                  >
                    <ArrowUp />
                  </Button>
                </span>
              </TooltipTrigger>
              <TooltipContent side="bottom" sideOffset={6}>
                Previous hunk
              </TooltipContent>
            </Tooltip>
            <Tooltip>
              <TooltipTrigger asChild>
                <span className="inline-flex">
                  <Button
                    size="icon-sm"
                    variant="ghost"
                    aria-label="Next hunk"
                    disabled={
                      !selectedDiff ||
                      (parsed.indexOf(selectedDiff) === parsed.length - 1 &&
                        hunk + 1 >= selectedDiff.diff.hunks.length)
                    }
                    onClick={() => {
                      if (!selectedDiff) return
                      if (hunk + 1 < selectedDiff.diff.hunks.length)
                        reveal(selectedDiff.path, hunk + 1)
                      else {
                        const next = parsed[parsed.indexOf(selectedDiff) + 1]
                        if (next) reveal(next.path)
                      }
                    }}
                  >
                    <ArrowDown />
                  </Button>
                </span>
              </TooltipTrigger>
              <TooltipContent side="bottom" sideOffset={6}>
                Next hunk
              </TooltipContent>
            </Tooltip>
            {canStageHunk ? (
              <LoadingButton
                pending={staging?.hunk !== undefined}
                size="sm"
                variant="ghost"
                disabled={hunkStagingDisabled}
                aria-label={comparison === "staged" ? "Unstage hunk" : "Stage hunk"}
                onClick={() => {
                  if (selectedDiff)
                    stage(
                      comparison === "staged" ? "unstage" : "stage",
                      [selectedDiff.path],
                      Math.min(hunk, selectedDiff.diff.hunks.length - 1)
                    )
                }}
              >
                {comparison === "staged" ? <Minus /> : <Plus />}
                {comparison === "staged" ? "Unstage" : "Stage"} hunk
              </LoadingButton>
            ) : null}

            <DropdownMenu>
              <Tooltip>
                <TooltipTrigger asChild>
                  <DropdownMenuTrigger asChild>
                    <Button variant="ghost" size="icon-sm" aria-label="Diff settings">
                      <Settings2 />
                    </Button>
                  </DropdownMenuTrigger>
                </TooltipTrigger>
                <TooltipContent side="bottom" sideOffset={6}>
                  Diff settings
                </TooltipContent>
              </Tooltip>
              <DropdownMenuContent align="end">
                <DropdownMenuGroup>
                  <DropdownMenuLabel>Diff layout</DropdownMenuLabel>
                  <DropdownMenuRadioGroup value={split ? "split" : "unified"}>
                    <DropdownMenuRadioItem value="unified" onSelect={() => setSplit(false)}>
                      <Rows3 /> Unified
                    </DropdownMenuRadioItem>
                    <DropdownMenuRadioItem value="split" onSelect={() => setSplit(true)}>
                      <Columns2 /> Split
                    </DropdownMenuRadioItem>
                  </DropdownMenuRadioGroup>
                </DropdownMenuGroup>
                <DropdownMenuSeparator />
                <DropdownMenuGroup>
                  <DropdownMenuCheckboxItem checked={wrap} onCheckedChange={setWrap}>
                    <TextWrap /> Wrap lines
                  </DropdownMenuCheckboxItem>
                </DropdownMenuGroup>
              </DropdownMenuContent>
            </DropdownMenu>
          </>
        ) : null}
        <Tooltip>
          <TooltipTrigger asChild>
            <span className="inline-flex">
              <LoadingButton
                pending={refresh.isPending || status.isFetching || review.isFetching}
                variant="ghost"
                size="icon-sm"
                aria-label="Refresh changes"
                disabled={busy || status.isFetching || review.isFetching}
                onClick={() => refresh.mutate()}
              >
                <RefreshCw />
              </LoadingButton>
            </span>
          </TooltipTrigger>
          <TooltipContent side="bottom" sideOffset={6}>
            Refresh changes
          </TooltipContent>
        </Tooltip>
        <DropdownMenu>
          <Tooltip>
            <TooltipTrigger asChild>
              <DropdownMenuTrigger asChild>
                <Button variant="ghost" size="icon-sm" aria-label="Git actions">
                  <MoreHorizontal />
                </Button>
              </DropdownMenuTrigger>
            </TooltipTrigger>
            <TooltipContent side="bottom" sideOffset={6}>
              Git actions
            </TooltipContent>
          </Tooltip>
          <DropdownMenuContent align="end">
            <DropdownMenuGroup>
              <DropdownMenuItem
                onSelect={(event) => {
                  event.preventDefault()
                  setStashPicker(true)
                }}
              >
                <Archive /> Browse stashes
              </DropdownMenuItem>
              <DropdownMenuItem
                disabled={stagingDisabled || changes.length === 0 || changes.length > 1000}
                onSelect={() =>
                  stage(
                    "stage",
                    changes.map((file) => file.path)
                  )
                }
              >
                <Plus /> Stage all changes
              </DropdownMenuItem>
              <DropdownMenuItem
                disabled={stagingDisabled || stagedFiles.length === 0 || stagedFiles.length > 500}
                onSelect={() =>
                  stage(
                    "unstage",
                    stagedFiles.flatMap((file) =>
                      file.previous_path ? [file.path, file.previous_path] : [file.path]
                    )
                  )
                }
              >
                <Minus /> Unstage all changes
              </DropdownMenuItem>
              <DropdownMenuItem
                disabled={busy || data.files.length === 0 || conflicts.length > 0}
                onSelect={() => setStashAction("stash_create")}
              >
                <Archive /> Stash changes...
              </DropdownMenuItem>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      {children}
    </div>
  )
}
