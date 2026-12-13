import { LoadingButton } from "@/components/interior/loading-button"
import { Controller } from "react-hook-form"
import {
  ArrowDown,
  ArrowUp,
  ChevronDown,
  GitCommitHorizontal,
  Sparkles,
  X,
  CircleAlert,
} from "lucide-react"
import { Button } from "@/components/ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import { Field, FieldGroup, FieldLabel, FieldDescription, FieldError } from "@/components/ui/field"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { wrapCommitDescription, type GitState } from "./use-git-changes"

export function CommitComposer({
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
}: GitState["commit"]) {
  if (stash) return null

  return (
    <div className="ml-auto flex flex-wrap items-center justify-end gap-1.5">
      <Tooltip>
        <TooltipTrigger asChild>
          <span className="inline-flex">
            <LoadingButton
              pending={sync.isPending && sync.variables.action === "pull"}
              variant="outline"
              size="sm"
              aria-label="Pull"
              disabled={syncDisabled || !data.remote_head || data.files.length > 0}
              onClick={() => sync.mutate({ action: "pull" })}
            >
              <ArrowDown />
              Pull
            </LoadingButton>
          </span>
        </TooltipTrigger>
        <TooltipContent side="bottom" sideOffset={6}>
          Pull remote changes
        </TooltipContent>
      </Tooltip>
      <Tooltip>
        <TooltipTrigger asChild>
          <span className="inline-flex">
            <LoadingButton
              pending={sync.isPending && sync.variables.action === "push"}
              variant="outline"
              size="sm"
              aria-label={data.remote_head === "" ? "Publish branch" : "Push"}
              disabled={syncDisabled}
              onClick={() => {
                sync.mutate({ action: "push" })
              }}
            >
              <ArrowUp />
              {data.remote_head === "" ? "Publish branch" : "Push"}
            </LoadingButton>
          </span>
        </TooltipTrigger>
        <TooltipContent side="bottom" sideOffset={6}>
          {data.remote_head === "" ? "Publish branch to remote" : "Push local commits"}
        </TooltipContent>
      </Tooltip>
      <Popover open={composerOpen} onOpenChange={setComposerOpen}>
        <PopoverTrigger asChild>
          <Button size="sm" disabled={stagingDisabled} aria-label="Commit changes">
            <GitCommitHorizontal data-icon="inline-start" /> Commit
            <span className="tabular-nums" aria-label={`${stagedFiles.length} staged`}>
              {stagedFiles.length}
            </span>
            <ChevronDown data-icon="inline-end" />
          </Button>
        </PopoverTrigger>
        <PopoverContent
          align="end"
          sideOffset={8}
          collisionPadding={12}
          onOpenAutoFocus={(event) => {
            event.preventDefault()
            subjectInput.current?.focus()
          }}
          aria-labelledby={`commit-title-${thread.worktree.id}`}
          className="max-h-[min(85svh,var(--radix-popover-content-available-height))] w-[min(35rem,calc(100vw-1.5rem))] gap-0 overflow-hidden p-0"
        >
          <div className="flex shrink-0 items-center justify-between border-b px-4 py-3">
            <h2 id={`commit-title-${thread.worktree.id}`} className="text-sm font-medium">
              Commit changes
            </h2>
            <Button
              variant="ghost"
              size="icon-sm"
              aria-label="Close commit form"
              onClick={() => setComposerOpen(false)}
            >
              <X />
            </Button>
          </div>
          <form
            className="flex min-h-0 flex-col"
            noValidate
            onSubmit={commitForm.handleSubmit((values) => {
              if (data.tree && !stagingDisabled)
                sync.mutate({
                  action: "commit",
                  expected_tree: data.tree,
                  message: `${values.message}\n\n${values.description}`.trim(),
                })
            })}
          >
            <FieldGroup className="gap-4 overflow-y-auto p-4">
              {!data.tree || !data.head || !stagedFiles.length ? (
                <FieldDescription>
                  {!data.tree
                    ? "Resolve conflicts before committing."
                    : !data.head
                      ? "This repository has no initial commit."
                      : "Stage changes to include them in this commit."}
                </FieldDescription>
              ) : null}
              <Controller
                name="message"
                control={commitForm.control}
                render={({ field, fieldState }) => (
                  <Field data-invalid={fieldState.invalid}>
                    <FieldLabel htmlFor={`commit-${thread.worktree.id}`} required>
                      Commit message
                    </FieldLabel>
                    <div className="relative font-mono text-base md:text-sm">
                      <Input
                        {...field}
                        ref={(node) => {
                          field.ref(node)
                          subjectInput.current = node
                        }}
                        aria-invalid={fieldState.invalid}
                        aria-describedby={
                          fieldState.invalid
                            ? `commit-subject-error-${thread.worktree.id}`
                            : undefined
                        }
                        id={`commit-${thread.worktree.id}`}
                        placeholder="Summarize your changes"
                        onScroll={(event) => {
                          if (subjectHighlight.current)
                            subjectHighlight.current.scrollLeft = event.currentTarget.scrollLeft
                        }}
                        required
                        maxLength={20_000}
                        disabled={busy || suggestion.isPending}
                      />
                      <div
                        ref={subjectHighlight}
                        aria-hidden="true"
                        className="pointer-events-none absolute inset-px flex items-center overflow-hidden px-2.5 text-transparent"
                      >
                        <span className="shrink-0 whitespace-pre">
                          {message.slice(0, 50)}
                          <mark className="bg-warning/25 text-transparent">
                            {message.slice(50)}
                          </mark>
                        </span>
                      </div>
                    </div>
                    <FieldError
                      id={`commit-subject-error-${thread.worktree.id}`}
                      errors={[fieldState.error]}
                    />
                  </Field>
                )}
              />
              <Controller
                name="description"
                control={commitForm.control}
                render={({ field, fieldState }) => (
                  <Field data-invalid={fieldState.invalid || commitMessage.length > 20_000}>
                    <FieldLabel htmlFor={`commit-description-${thread.worktree.id}`}>
                      Extended description
                    </FieldLabel>
                    <Textarea
                      {...field}
                      id={`commit-description-${thread.worktree.id}`}
                      placeholder="Add an optional extended description…"
                      onChange={(event) => {
                        const input = event.currentTarget
                        const value = input.value
                        const wrapped = wrapCommitDescription(value)
                        if (wrapped !== value) {
                          const start = wrapCommitDescription(
                            value.slice(0, input.selectionStart)
                          ).length
                          const end = wrapCommitDescription(
                            value.slice(0, input.selectionEnd)
                          ).length
                          input.value = wrapped
                          input.setSelectionRange(start, end)
                        }
                        field.onChange(wrapped)
                      }}
                      maxLength={20_000}
                      disabled={busy || suggestion.isPending}
                      aria-invalid={fieldState.invalid || commitMessage.length > 20_000}
                      aria-describedby={
                        fieldState.invalid || commitMessage.length > 20_000
                          ? `commit-error-${thread.worktree.id}`
                          : undefined
                      }
                      className="h-32 min-h-24 resize-y font-mono"
                    />
                    {fieldState.invalid || commitMessage.length > 20_000 ? (
                      <FieldError id={`commit-error-${thread.worktree.id}`}>
                        Keep the message and description within 20,000 characters combined.
                      </FieldError>
                    ) : null}
                  </Field>
                )}
              />
            </FieldGroup>
            {sync.error && sync.variables?.action === "commit" ? (
              <Alert variant="destructive" className="mx-4 mb-4 w-auto">
                <CircleAlert aria-hidden="true" />
                <AlertDescription>{sync.error.message}</AlertDescription>
              </Alert>
            ) : null}
            <div className="flex shrink-0 items-center gap-2 border-t p-3">
              <span className="mr-auto text-xs text-muted-foreground tabular-nums">
                {stagedFiles.length} staged
              </span>
              <Tooltip>
                <TooltipTrigger asChild>
                  <LoadingButton
                    pending={suggestion.isPending}
                    type="button"
                    variant="ghost"
                    size="icon-sm"
                    aria-label="Generate commit message"
                    disabled={stagingDisabled || suggestion.isPending || !stagedFiles.length}
                    onClick={() => suggestion.mutate()}
                  >
                    <Sparkles />
                  </LoadingButton>
                </TooltipTrigger>
                <TooltipContent>Generate commit message</TooltipContent>
              </Tooltip>
              <LoadingButton
                pending={sync.isPending && sync.variables.action === "commit"}
                type="submit"
                size="sm"
                disabled={
                  stagingDisabled ||
                  suggestion.isPending ||
                  !data.tree ||
                  !data.head ||
                  !stagedFiles.length
                }
              >
                <GitCommitHorizontal /> Commit staged
              </LoadingButton>
            </div>
          </form>
        </PopoverContent>
      </Popover>
    </div>
  )
}
