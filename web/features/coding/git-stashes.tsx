import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { LoadingButton } from "@/components/interior/loading-button"
import { LegendList } from "@legendapp/list/react"
import { Archive, ArchiveRestore, ChevronRight, Plus, Trash2, CircleAlert } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Field, FieldGroup, FieldLabel, FieldDescription } from "@/components/ui/field"
import { Alert, AlertDescription } from "@/components/ui/alert"
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogDescription,
  DialogFooter,
} from "@/components/ui/dialog"
import { Empty, EmptyHeader, EmptyTitle, EmptyDescription } from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { comparisons, type GitState } from "./use-git-changes"

export function StashDialogs({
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
}: GitState["stashes"]) {
  return (
    <>
      <Dialog open={stashPicker} onOpenChange={setStashPicker}>
        <DialogContent className="sm:max-w-xl">
          <DialogHeader>
            <DialogTitle>Stashes</DialogTitle>
            <DialogDescription>
              Saved changes shared by this repository&apos;s worktrees.
            </DialogDescription>
          </DialogHeader>
          <Input
            aria-label="Filter stashes"
            placeholder="Filter saved changes..."
            value={stashFilter}
            onChange={(event) => setStashFilter(event.target.value)}
          />
          {stashes.error ? (
            <Alert variant="destructive">
              <CircleAlert aria-hidden="true" />
              <AlertDescription>{stashes.error.message}</AlertDescription>
              <Button variant="outline" size="sm" onClick={() => void stashes.refetch()}>
                Retry
              </Button>
            </Alert>
          ) : null}
          {stashes.isPending ? (
            <Spinner />
          ) : filteredStashes?.length ? (
            <div className="h-80 min-w-0">
              <LegendList
                data={filteredStashes}
                keyExtractor={(stash) => stash.oid}
                estimatedItemSize={64}
                style={{ height: "100%" }}
                renderItem={({ item }) => (
                  <Button
                    variant="ghost"
                    className="h-16 w-full justify-start"
                    onClick={() => {
                      setStash(item)
                      setStashPicker(false)
                      setSelected(undefined)
                      onExpand()
                    }}
                  >
                    <Archive />
                    <span className="flex min-w-0 flex-1 flex-col items-start gap-1">
                      <span className="w-full truncate text-left">{item.message}</span>
                      <span className="text-xs text-muted-foreground" title={item.created_at}>
                        {item.reference} · {new Date(item.created_at).toLocaleString()}
                      </span>
                    </span>
                    <ChevronRight />
                  </Button>
                )}
              />
            </div>
          ) : !stashes.error ? (
            <Empty>
              <EmptyHeader>
                <EmptyTitle>{stashFilter ? "No matching stashes" : "No saved changes"}</EmptyTitle>
                <EmptyDescription>
                  {stashFilter
                    ? "Try another search or clear the filter."
                    : "Stash your changes to return to them later."}
                </EmptyDescription>
              </EmptyHeader>
            </Empty>
          ) : null}
          <DialogFooter>
            <Button
              variant="outline"
              disabled={!data.files.length || conflicts.length > 0}
              onClick={() => {
                setStashPicker(false)
                setStashAction("stash_create")
              }}
            >
              <Plus /> Stash changes
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <Dialog
        open={stashAction !== undefined}
        onOpenChange={(open) => {
          if (!open && !busy) setStashAction(undefined)
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>
              {stashAction === "stash_create"
                ? "Stash changes"
                : stashAction === "stash_drop"
                  ? "Drop saved changes?"
                  : stashAction === "stash_pop"
                    ? "Apply and remove stash?"
                    : "Apply saved changes"}
            </DialogTitle>
            <DialogDescription>
              {stashAction === "stash_create"
                ? "Save local changes before moving on to another task."
                : stashAction === "stash_drop"
                  ? "This removes the saved entry without applying it. This action cannot be undone here."
                  : `Restore into ${data.branch || thread.worktree.branch}. ${stashAction === "stash_pop" ? "The entry is removed only after a successful apply." : "The saved entry will be kept."}`}
            </DialogDescription>
          </DialogHeader>
          {stashAction === "stash_create" ? (
            <FieldGroup>
              <Field>
                <FieldLabel htmlFor="stash-message">Message</FieldLabel>
                <Input
                  id="stash-message"
                  placeholder="What are you setting aside?"
                  value={stashMessage}
                  onChange={(event) => setStashMessage(event.target.value)}
                  maxLength={1000}
                />
              </Field>
              <Field>
                <FieldLabel>Changes to save</FieldLabel>
                <Tabs
                  value={stashScope}
                  onValueChange={(value) => {
                    const choice = comparisons.find((item) => item.value === value)
                    if (choice) setStashScope(choice.value)
                  }}
                >
                  <TabsList>
                    {comparisons.map((item) => (
                      <TabsTrigger key={item.value} value={item.value}>
                        {item.value === "unstaged" ? "Tracked" : item.label}
                      </TabsTrigger>
                    ))}
                  </TabsList>
                </Tabs>
                <FieldDescription>
                  {stashScope === "all"
                    ? "Includes untracked files. Ignored files stay in place."
                    : stashScope === "staged"
                      ? "Saves only staged content, leaving unstaged edits in place."
                      : "Saves tracked changes, including newly staged files."}
                </FieldDescription>
              </Field>
            </FieldGroup>
          ) : (
            <>
              <p className="truncate font-mono text-sm" title={stash?.message}>
                {stash?.message}
              </p>
              {stashAction !== "stash_drop" ? (
                <Field orientation="horizontal">
                  <Checkbox
                    id="restore-index"
                    checked={restoreIndex}
                    onCheckedChange={(value) => setRestoreIndex(value === true)}
                  />
                  <FieldLabel htmlFor="restore-index">Restore staging</FieldLabel>
                </Field>
              ) : null}
            </>
          )}
          <DialogFooter>
            <Button variant="outline" disabled={busy} onClick={() => setStashAction(undefined)}>
              Cancel
            </Button>
            {stashAction === "stash_drop" ? (
              <HoldToConfirm pending={busy} variant="destructive" onConfirm={confirmStash}>
                <Trash2 />
                Hold to drop stash
              </HoldToConfirm>
            ) : (
              <LoadingButton pending={busy} onClick={confirmStash}>
                <ArchiveRestore />
                {stashAction === "stash_create"
                  ? "Stash changes"
                  : stashAction === "stash_pop"
                    ? "Apply and remove"
                    : "Apply and keep"}
              </LoadingButton>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
