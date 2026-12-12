import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { Trash2 } from "lucide-react"
import { toast } from "sonner"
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
import { Field, FieldLabel } from "@/components/ui/field"
import {
  createAgentDirectory,
  createAgentFile,
  deleteAgentEntry,
  renameAgentEntry,
} from "@/lib/gateway/client/sdk.gen"
import {
  type EntryAction,
  agentFilesQueryOptions,
  agentFileSearchQueryOptions,
} from "./file-queries"

export function EntryDialog({
  action,
  agentName,
  onClose,
  onDelete,
  onOpen,
  onRename,
  root,
  workspaceId,
}: {
  action: EntryAction
  agentName: string
  onClose: () => void
  onDelete: (path: string) => void
  onOpen: (path: string) => void
  onRename: (path: string, target: string) => void
  root: string
  workspaceId: string
}) {
  const queryClient = useQueryClient()
  const nameId = React.useId()
  const [name, setName] = React.useState("entry" in action ? action.entry.name : "")
  const searchQueryKey = agentFileSearchQueryOptions(
    agentName,
    workspaceId,
    root,
    ""
  ).queryKey.slice(0, 3)

  const { kind } = action
  const pendingLabel = {
    file: "Creating file...",
    directory: "Creating folder...",
    rename: "Renaming...",
    delete: "Deleting...",
  }[kind]
  const label =
    "entry" in action
      ? `${kind === "rename" ? "Rename" : "Delete"} ${action.entry.name}`
      : kind === "file"
        ? "New file"
        : "New folder"
  const { mutate: confirmEntry, isPending: pending } = useMutation({
    mutationFn: async () => {
      const call = {
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName },
        throwOnError: true as const,
      }
      const entry = "entry" in action ? action.entry : undefined
      const slash = entry?.path.lastIndexOf("/") ?? -1
      const parent =
        "parent" in action ? action.parent : slash === -1 ? "." : action.entry.path.slice(0, slash)
      const path = parent === "." ? name.trim() : `${parent}/${name.trim()}`
      if (kind === "file") await createAgentFile({ ...call, body: { path } })
      else if (kind === "directory") await createAgentDirectory({ ...call, body: { path } })
      else if (kind === "rename")
        await renameAgentEntry({ ...call, body: { path: action.entry.path, target: path } })
      else await deleteAgentEntry({ ...call, query: { path: action.entry.path } })
      return { parent, path, folder: kind === "directory" || entry?.type === "directory" }
    },
    onError: (error) => toast.error(label, { description: error.message }),
    onSuccess: ({ parent, path, folder }) => {
      const verb = kind === "delete" ? "deleted" : kind === "rename" ? "renamed" : "created"
      toast.success(`${folder ? "Folder" : "File"} ${verb}`)
      void queryClient.invalidateQueries({ queryKey: searchQueryKey })
      void queryClient.invalidateQueries({
        queryKey: agentFilesQueryOptions(agentName, workspaceId, root, parent).queryKey,
      })
      if (kind === "file") onOpen(path)
      if (kind === "rename") onRename(action.entry.path, path)
      if (kind === "delete") onDelete(action.entry.path)
      onClose()
    },
  })
  return (
    <Dialog open onOpenChange={(open) => !open && !pending && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{label}</DialogTitle>
          <DialogDescription>
            {action.kind === "delete"
              ? "This permanently removes the entry and everything inside it."
              : "Paths are relative to the selected folder."}
          </DialogDescription>
        </DialogHeader>
        {action.kind !== "delete" ? (
          <Field>
            <FieldLabel htmlFor={nameId} required>
              Name
            </FieldLabel>
            <Input
              id={nameId}
              required
              aria-label={
                action.kind === "directory" ||
                (action.kind === "rename" && action.entry.type === "directory")
                  ? "Folder name"
                  : "File name"
              }
              autoFocus
              autoComplete="off"
              disabled={pending}
              name="entry-name"
              onChange={(event) => setName(event.target.value)}
              placeholder={action.kind === "directory" ? "folder-name..." : "filename.md..."}
              spellCheck={false}
              value={name}
            />
          </Field>
        ) : null}
        <DialogFooter>
          <Button disabled={pending} onClick={onClose} variant="outline">
            Cancel
          </Button>
          {action.kind === "delete" ? (
            <HoldToConfirm
              pending={pending}
              data-dialog-submit
              variant="destructive"
              onConfirm={confirmEntry}
            >
              <Trash2 />
              Hold to delete
            </HoldToConfirm>
          ) : (
            <LoadingButton
              pending={pending}
              data-dialog-submit
              disabled={!name.trim()}
              onClick={() => confirmEntry()}
            >
              {pending ? pendingLabel : "Continue"}
            </LoadingButton>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
