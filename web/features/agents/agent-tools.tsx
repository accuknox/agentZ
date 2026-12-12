"use client"

import dynamic from "next/dynamic"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { useMemo, useState, useTransition, type ReactNode } from "react"
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query"
import { useTable, type ColumnDef } from "@tanstack/react-table"
import { CircleAlert, MoreHorizontal, Pencil, RefreshCw, Trash2, Wrench } from "lucide-react"
import { toast } from "sonner"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Spinner } from "@/components/ui/spinner"
import { deleteAgentToolAction } from "@/features/agents/actions"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { cn } from "@/lib/utils"
import {
  listAgentTools,
  type AgentTool,
  type AgentTools as ToolConfiguration,
} from "@/lib/gateway/client"

const ToolUpload = dynamic(() => import("./tool-upload").then((m) => m.ToolUpload), {
  loading: () => null,
})

const layout = {
  name: { minWidth: 224, contentMaxWidth: 320 },
  description: { minWidth: 256, contentMaxWidth: 320, hiddenBelow: "@4xl" },
  filename: { minWidth: 160, contentMaxWidth: 192, hiddenBelow: "@md", fold: true },
  inputs: { minWidth: 80, width: 80, align: "end", hiddenBelow: "@xl" },
  actions: { minWidth: 64, width: 64, align: "end" },
} satisfies Record<string, AdminColumnLayout>

function ToolsHeading({ children }: { children: ReactNode }) {
  return (
    <div className="flex flex-wrap items-start justify-between gap-3 px-4 md:px-6">
      <div className="flex flex-col gap-1">
        <h2 className="text-lg font-medium">Custom tools</h2>
        <p className="text-sm text-muted-foreground">
          Convert your existing bash/python/node scripts into tools your agent can call.
        </p>
      </div>
      {children}
    </div>
  )
}

const skeletonColumns: ColumnDef<AdminTableFeatures, AgentTool>[] = [
  { id: "name", header: "Tool" },
  { id: "description", header: "Description" },
  { id: "filename", header: "Script" },
  { id: "inputs", header: "Inputs" },
  { id: "actions" },
]

export function AgentToolsSkeleton() {
  "use no memo"

  const table = useTable({ data: [], columns: skeletonColumns, features: adminTableFeatures })
  return (
    <section role="status" aria-label="Loading tools" className="flex min-w-0 flex-col gap-4">
      <ToolsHeading>
        <Skeleton className="h-8 w-28 rounded-md" />
      </ToolsHeading>
      <AdminDataGrid
        ariaLabel="Custom tools"
        emptyState={null}
        layout={layout}
        loading
        loadingRows={3}
        rows={[]}
        table={table}
      />
    </section>
  )
}

/** AgentTools keeps uploaded definitions and rollout status scoped to one agent. */
export function AgentTools({
  agentName,
  workspaceId,
  initial,
}: {
  agentName: string
  workspaceId: string
  initial: ToolConfiguration
}) {
  "use no memo"

  const client = useQueryClient()
  const queryKey = ["agentTools", workspaceId, agentName] as const
  const options = queryOptions({
    queryKey,
    initialData: initial,
    queryFn: async ({ signal }) => {
      const result = await listAgentTools({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName },
        signal,
      })
      if (result.error) throw new Error(result.error.message)
      return result.data
    },
    refetchInterval: (query) => (query.state.data?.applied ? false : 2000),
    retry: false,
  })
  const query = useQuery(options)
  const config = query.data
  const failed = query.isError || config.status === "DEGRADED"
  const [upload, setUpload] = useState<{ tool?: AgentTool; version: string }>()
  const [deleting, setDeleting] = useState<{ tool: AgentTool; version: string }>()
  const [deleteError, setDeleteError] = useState<string>()
  const [pending, startTransition] = useTransition()

  // Stable cells keep an open action menu mounted during status polling.
  const columns = useMemo<ColumnDef<AdminTableFeatures, AgentTool>[]>(
    () => [
      {
        accessorKey: "name",
        header: "Tool",
        cell: ({ row }) => (
          <span className="flex min-w-0 flex-col">
            <span className="truncate font-mono font-medium" title={row.original.name}>
              {row.original.name}
            </span>
            <span
              className={cn(
                "truncate font-mono text-xs text-muted-foreground",
                whileHidden(layout.filename)
              )}
            >
              {row.original.filename}
            </span>
          </span>
        ),
      },
      {
        accessorKey: "description",
        header: "Description",
        cell: ({ row }) => (
          <span className="block truncate text-muted-foreground" title={row.original.description}>
            {row.original.description}
          </span>
        ),
      },
      {
        accessorKey: "filename",
        header: "Script",
        cell: ({ row }) => (
          <span className="block truncate font-mono text-xs" title={row.original.filename}>
            {row.original.filename}
          </span>
        ),
      },
      {
        id: "inputs",
        header: "Inputs",
        cell: ({ row }) => row.original.inputs.length,
      },
      {
        id: "actions",
        cell: ({ row }) => (
          <div
            className="flex justify-end"
            onClick={(event) => event.stopPropagation()}
            onKeyDown={(event) => event.stopPropagation()}
          >
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  variant="ghost"
                  size="icon"
                  aria-label={`Open menu for ${row.original.name}`}
                >
                  <MoreHorizontal aria-hidden="true" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuGroup>
                  <DropdownMenuItem
                    onSelect={() =>
                      setUpload({ tool: row.original, version: config.resource_version })
                    }
                  >
                    <Pencil aria-hidden="true" /> Edit
                  </DropdownMenuItem>
                  <DropdownMenuItem
                    variant="destructive"
                    onSelect={() => {
                      setDeleting({ tool: row.original, version: config.resource_version })
                      setDeleteError(undefined)
                    }}
                  >
                    <Trash2 aria-hidden="true" /> Delete
                  </DropdownMenuItem>
                </DropdownMenuGroup>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        ),
      },
    ],
    [config.resource_version]
  )
  const table = useTable({
    data: config.tools,
    columns,
    features: adminTableFeatures,
    getRowId: (tool) => tool.name,
    enableSorting: false,
  })

  async function saved(next: ToolConfiguration) {
    await client.cancelQueries({ queryKey })
    client.setQueryData(queryKey, next)
    setUpload(undefined)
  }

  return (
    <section className="flex min-w-0 flex-col gap-4">
      <ToolsHeading>
        <Button
          disabled={config.tools.length >= 32}
          onClick={() => setUpload({ version: config.resource_version })}
        >
          <Wrench aria-hidden="true" /> Create tool
        </Button>
      </ToolsHeading>

      {!config.applied || query.error ? (
        <Alert
          className={cn(
            "mx-4 w-auto gap-x-3 rounded-lg border-2 border-dashed p-4 md:mx-6",
            failed
              ? "border-destructive bg-destructive/5"
              : "border-primary bg-primary/5 text-primary"
          )}
          variant={failed ? "destructive" : "default"}
        >
          {failed ? (
            <CircleAlert aria-hidden="true" />
          ) : (
            <Spinner aria-hidden="true" className="motion-reduce:animate-none" />
          )}
          <AlertTitle>
            {query.error
              ? "Tools could not be refreshed"
              : config.status === "DEGRADED"
                ? "Tools could not be applied"
                : "Applying tools"}
          </AlertTitle>
          <AlertDescription className="text-muted-foreground">
            {query.error?.message ?? config.message}
          </AlertDescription>
        </Alert>
      ) : null}

      <AdminDataGrid
        ariaLabel="Custom tools"
        rows={config.tools}
        table={table}
        layout={layout}
        onRowActivate={(tool) => setUpload({ tool, version: config.resource_version })}
        rowAriaLabel={(tool) => `Edit tool ${tool.name}`}
        emptyState={
          <AdministrationState
            kind="empty"
            title="No custom tools yet"
            description="Upload a Bash, Python, or Node.js script. Define its inputs and the agent will know how to call it."
          />
        }
      />
      {upload ? (
        <ToolUpload
          key={upload.version}
          agentName={agentName}
          workspaceId={workspaceId}
          existing={upload.tool}
          version={upload.version}
          onClose={() => setUpload(undefined)}
          onSaved={saved}
          onReload={async () => {
            const result = await query.refetch()
            if (!result.isSuccess) throw result.error ?? new Error("Tools could not be refreshed.")
            const tool = result.data.tools.find((tool) => tool.name === upload.tool?.name)
            if (upload.tool && !tool) {
              setUpload(undefined)
              toast.info("This tool has been deleted")
              return
            }
            setUpload({ tool, version: result.data.resource_version })
          }}
        />
      ) : null}

      <Dialog
        open={deleting !== undefined}
        onOpenChange={(open) => {
          if (!open && !pending) setDeleting(undefined)
        }}
      >
        <DialogContent className="gap-5 sm:max-w-lg">
          <DialogHeader className="pr-6">
            <DialogTitle className="leading-snug wrap-anywhere">
              Delete {deleting?.tool.name}?
            </DialogTitle>
            <DialogDescription>
              The agent will stop offering this tool after its runtime updates. This restarts the
              runtime and can interrupt active work.
            </DialogDescription>
          </DialogHeader>
          <div className="flex min-w-0 flex-col gap-1 text-sm wrap-anywhere">
            <p className="font-mono">{deleting?.tool.filename}</p>
            <p className="text-muted-foreground">{deleting?.tool.description}</p>
          </div>
          {deleteError ? (
            <Alert variant="destructive" className="gap-x-3">
              <CircleAlert aria-hidden="true" />
              <AlertDescription className="flex flex-col items-start gap-3">
                <span>{deleteError}</span>
                <Button
                  disabled={pending}
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    startTransition(async () => {
                      const result = await query.refetch()
                      if (!result.isSuccess) {
                        setDeleteError(result.error?.message ?? "Tools could not be refreshed.")
                        return
                      }
                      const tool = result.data.tools.find(
                        (tool) => tool.name === deleting?.tool.name
                      )
                      setDeleting(
                        tool ? { tool, version: result.data.resource_version } : undefined
                      )
                      setDeleteError(undefined)
                    })
                  }}
                >
                  <RefreshCw aria-hidden="true" data-icon="inline-start" /> Reload tool
                </Button>
              </AlertDescription>
            </Alert>
          ) : null}
          <DialogFooter>
            <Button disabled={pending} onClick={() => setDeleting(undefined)} variant="outline">
              Cancel
            </Button>
            <HoldToConfirm
              pending={pending}
              variant="destructive"
              onConfirm={() => {
                if (!deleting) return
                startTransition(async () => {
                  try {
                    const result = await deleteAgentToolAction(
                      workspaceId,
                      agentName,
                      deleting.tool.name,
                      deleting.version
                    )
                    if (result.error) {
                      setDeleteError(result.error.message)
                      return
                    }
                    await saved(result.data)
                    setDeleting(undefined)
                    toast.success("Tool deleted")
                  } catch {
                    setDeleteError(
                      "Deletion could not be confirmed. Refresh the tools before trying again."
                    )
                  }
                })
              }}
            >
              <Trash2 aria-hidden="true" data-icon="inline-start" /> Hold to delete tool
            </HoldToConfirm>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </section>
  )
}
