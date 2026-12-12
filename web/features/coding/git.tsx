"use client"

import { RefreshCw, CircleAlert, TriangleAlert } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Alert, AlertTitle, AlertDescription } from "@/components/ui/alert"
import { Empty, EmptyHeader, EmptyTitle } from "@/components/ui/empty"
import { GitToolbar } from "./git-toolbar"
import { CommitComposer } from "./git-commit"
import { GitReview } from "./git-review"
import { StashDialogs } from "./git-stashes"
import { type GitChangesProps, useGitChanges } from "./use-git-changes"

export function GitChanges(props: GitChangesProps) {
  const { status } = props
  const state = useGitChanges(props)
  if (!state && status.error) {
    return (
      <Alert variant="destructive" className="p-4">
        <CircleAlert aria-hidden="true" />
        <AlertTitle>Could not load repository</AlertTitle>
        <AlertDescription>{status.error.message}</AlertDescription>
        <Button
          variant="outline"
          size="sm"
          disabled={status.isFetching}
          onClick={() => void status.refetch()}
        >
          <RefreshCw data-icon="inline-start" /> Retry
        </Button>
      </Alert>
    )
  }

  if (!state)
    return (
      <Empty>
        <EmptyHeader>
          <EmptyTitle>Loading repository</EmptyTitle>
        </EmptyHeader>
      </Empty>
    )

  const { data, conflicts } = state
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {status.error ? (
        <Alert variant="warning" className="shrink-0 px-4 py-2">
          <TriangleAlert aria-hidden="true" />
          <AlertTitle>Repository refresh failed</AlertTitle>
          <AlertDescription>{status.error.message}</AlertDescription>
        </Alert>
      ) : null}
      {data.remote_error ? (
        <Alert variant="destructive" className="shrink-0 px-4 py-2">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>{data.remote_error}</AlertDescription>
        </Alert>
      ) : null}
      {conflicts.length ? (
        <Alert variant="warning" className="shrink-0 px-4 py-2">
          <TriangleAlert aria-hidden="true" />
          <AlertTitle>
            {conflicts.length} conflicted {conflicts.length === 1 ? "file" : "files"}
          </AlertTitle>
          <AlertDescription>
            Edit each conflicted file, then stage it to mark the conflict resolved.
          </AlertDescription>
        </Alert>
      ) : null}
      <GitToolbar {...state.toolbar}>
        <CommitComposer {...state.commit} />
      </GitToolbar>
      <GitReview {...state.review} />
      <StashDialogs {...state.stashes} />{" "}
    </div>
  )
}
