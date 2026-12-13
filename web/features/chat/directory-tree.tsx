import * as React from "react"
import { useQuery } from "@tanstack/react-query"
import {
  Braces,
  Copy,
  Download,
  File,
  FileArchive,
  FileCode2,
  FileImage,
  FilePlus2,
  FileSpreadsheet,
  FileText,
  FolderPlus,
  Pencil,
  Presentation,
  RefreshCw,
  Trash2,
  CircleAlert,
} from "lucide-react"
import { toast } from "sonner"
import { FileTreeFile, FileTreeFolder } from "@/components/ai-elements/file-tree"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuGroup,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "@/components/ui/context-menu"
import { Spinner } from "@/components/ui/spinner"
import { cn } from "@/lib/utils"
import { type EntryAction, downloadAgentFile, agentFilesQueryOptions } from "./file-queries"

type DirectoryTreeProps = {
  agentName: string
  moveOperation: MoveOperation | null
  onAction: (action: EntryAction) => void
  onMove: (path: string, directory: string) => void
  path: string
  root: string
  workspaceId: string
}

type MoveOperation = {
  directory: string
  path: string
}

export const fileDragType = "application/x-agentz-file-path"

export function DirectoryTree({
  agentName,
  moveOperation,
  onAction,
  onMove,
  path,
  root,
  workspaceId,
}: DirectoryTreeProps) {
  const [dropPath, setDropPath] = React.useState<string | null>(null)
  const directoryQuery = useQuery(agentFilesQueryOptions(agentName, workspaceId, root, path))

  if (directoryQuery.isPending) {
    return (
      <div
        aria-live="polite"
        className="flex items-center gap-2 px-3 py-2 text-sm text-muted-foreground"
        role="status"
      >
        <Spinner className="size-3" /> Loading…
      </div>
    )
  }

  if (directoryQuery.isError) {
    return (
      <Alert variant="destructive" className="px-3 py-2">
        <CircleAlert aria-hidden="true" />
        <AlertDescription>Could not load directory.</AlertDescription>
        <Button variant="ghost" size="sm" onClick={() => void directoryQuery.refetch()}>
          <RefreshCw data-icon="inline-start" /> Retry directory
        </Button>
      </Alert>
    )
  }

  return directoryQuery.data.map((entry) => {
    const directory = entry.type === "directory"
    const menu = (
      <ContextMenuContent className="min-w-44">
        <ContextMenuGroup>
          <ContextMenuItem
            onSelect={() => {
              void navigator.clipboard
                .writeText(entry.path)
                .then(() => toast.success("Path copied"))
                .catch(() => toast.error("Could not copy path"))
            }}
          >
            <Copy /> Copy path
          </ContextMenuItem>
          {!directory ? (
            <ContextMenuItem
              onSelect={() =>
                void downloadAgentFile(agentName, workspaceId, entry.path, entry.name)
              }
            >
              <Download /> Save
            </ContextMenuItem>
          ) : null}
          {directory ? (
            <>
              <ContextMenuSeparator />
              <ContextMenuItem
                disabled={moveOperation !== null}
                onSelect={() => onAction({ kind: "file", parent: entry.path })}
              >
                <FilePlus2 /> New file
              </ContextMenuItem>
              <ContextMenuItem
                disabled={moveOperation !== null}
                onSelect={() => onAction({ kind: "directory", parent: entry.path })}
              >
                <FolderPlus /> New folder
              </ContextMenuItem>
            </>
          ) : null}
          <ContextMenuSeparator />
          <ContextMenuItem
            disabled={moveOperation !== null}
            onSelect={() => onAction({ kind: "rename", entry })}
          >
            <Pencil /> Rename
          </ContextMenuItem>
          <ContextMenuItem
            disabled={moveOperation !== null}
            onSelect={() => onAction({ kind: "delete", entry })}
            variant="destructive"
          >
            <Trash2 /> Delete
          </ContextMenuItem>
        </ContextMenuGroup>
      </ContextMenuContent>
    )

    if (directory) {
      return (
        <ContextMenu key={entry.path}>
          <ContextMenuTrigger asChild>
            <FileTreeFolder
              aria-busy={moveOperation?.path === entry.path}
              className={cn(
                "select-none",
                moveOperation?.path === entry.path && "text-muted-foreground italic"
              )}
              data-drop-target={dropPath === entry.path}
              data-move-target={moveOperation?.directory === entry.path}
              draggable={moveOperation === null}
              name={entry.name}
              onDragEnd={() => setDropPath(null)}
              onDragLeave={() => setDropPath(null)}
              onDragOver={(event) => {
                if (moveOperation || !event.dataTransfer.types.includes(fileDragType)) return
                event.preventDefault()
                event.stopPropagation()
                event.dataTransfer.dropEffect = "move"
                setDropPath(entry.path)
              }}
              onDragStart={(event) => {
                event.stopPropagation()
                event.dataTransfer.setData(fileDragType, entry.path)
                event.dataTransfer.effectAllowed = "move"
              }}
              onDrop={(event) => {
                event.preventDefault()
                event.stopPropagation()
                setDropPath(null)
                if (moveOperation) return
                onMove(event.dataTransfer.getData(fileDragType), entry.path)
              }}
              onContextMenu={(event) => event.stopPropagation()}
              path={entry.path}
            >
              <DirectoryTree
                agentName={agentName}
                moveOperation={moveOperation}
                onAction={onAction}
                onMove={onMove}
                path={entry.path}
                root={root}
                workspaceId={workspaceId}
              />
            </FileTreeFolder>
          </ContextMenuTrigger>
          {menu}
        </ContextMenu>
      )
    }

    return (
      <ContextMenu key={entry.path}>
        <ContextMenuTrigger asChild>
          <FileTreeFile
            aria-busy={moveOperation?.path === entry.path}
            className={cn(
              "select-none",
              moveOperation?.path === entry.path && "text-muted-foreground italic"
            )}
            draggable={moveOperation === null}
            name={entry.name}
            onDragStart={(event) => {
              event.stopPropagation()
              event.dataTransfer.setData(fileDragType, entry.path)
              event.dataTransfer.effectAllowed = "move"
            }}
            onContextMenu={(event) => event.stopPropagation()}
            path={entry.path}
          />
        </ContextMenuTrigger>
        {menu}
      </ContextMenu>
    )
  })
}

export function FileTypeIcon({
  className = "text-primary",
  name,
}: {
  className?: string
  name: string
}) {
  const extension = name.slice(name.lastIndexOf(".") + 1).toLowerCase()

  if (["png", "jpg", "jpeg", "gif", "svg", "webp"].includes(extension)) {
    return <FileImage className={cn("size-4", className)} />
  }
  if (["zip", "gz", "tgz", "rar", "7z"].includes(extension)) {
    return <FileArchive className={cn("size-4", className)} />
  }
  if (["csv", "tsv", "xls", "xlsx"].includes(extension)) {
    return <FileSpreadsheet className={cn("size-4", className)} />
  }
  if (extension === "docx") {
    return <FileText className={cn("size-4", className)} />
  }
  if (extension === "pptx") {
    return <Presentation className={cn("size-4", className)} />
  }
  if (
    ["c", "cpp", "css", "go", "html", "java", "js", "jsx", "py", "rs", "tsx", "ts"].includes(
      extension
    )
  ) {
    return <FileCode2 className={cn("size-4", className)} />
  }
  if (["json", "jsonc", "toml", "yaml", "yml"].includes(extension)) {
    return <Braces className={cn("size-4", className)} />
  }

  return <File className={cn("size-4", className)} />
}
