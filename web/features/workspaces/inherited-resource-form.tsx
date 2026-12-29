"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import Link from "next/link"
import * as React from "react"
import { toast } from "sonner"
import { CircleAlert, ListTree } from "lucide-react"
import { type ColumnDef, type SortingState, useTable } from "@tanstack/react-table"
import {
  replaceWorkspaceInheritanceAction,
  type WorkspaceInheritanceFormState,
} from "@/features/workspaces/actions"
import { Skeleton } from "@/components/ui/skeleton"
import { AdministrationState } from "@/components/administration"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
} from "@/components/admin-data-grid"
import { Checkbox } from "@/components/ui/checkbox"
import { Status, statuses } from "@/components/status"
import { useRefreshWhenSettled } from "@/hooks/use-refresh-when-settled"
import { browserCall } from "@/lib/gateway/call"
import { listWorkspaceInheritedResources } from "@/lib/gateway/client"
import type {
  InheritedResourceType,
  InheritedResourceSortByQuery,
  InheritedResourceSortOrderQuery,
  WorkspaceInheritedResource,
} from "@/lib/gateway/client"
import { DisabledReason } from "@/components/ui/tooltip"
import { useServerSorting } from "@/lib/use-token-pagination"

const layout: Record<string, AdminColumnLayout> = {
  selected: { minWidth: 64, width: 64 },
  name: { minWidth: 224, contentMaxWidth: 320 },
  source: { minWidth: 144, width: 144 },
  status: { minWidth: 128, width: 128 },
  consumers: { minWidth: 256, contentMaxWidth: 384 },
}

type InheritedResourceFormProps = {
  displayNames?: Record<string, string>
  icons: Record<string, React.ReactNode>
  label: string
  orgSlug: string
  resourceType: InheritedResourceType
  resources?: WorkspaceInheritedResource[]
  sortBy: InheritedResourceSortByQuery
  sortOrder: InheritedResourceSortOrderQuery
  /** Lets the page follow a change its cluster has not confirmed. */
  workspace?: { organizationId: string; id: string }
  /** Why the workspace's cluster could not be read. The rows are then the last known selection. */
  unavailable?: string
  workspaceSlug: string
}

/** Without resources, the grid holds its loading layout. */
export function InheritedResourceForm(props: InheritedResourceFormProps) {
  "use no memo"
  const {
    displayNames,
    icons,
    label,
    orgSlug,
    resourceType,
    resources = [],
    sortBy,
    sortOrder,
    unavailable,
    workspace,
    workspaceSlug,
  } = props
  const waiting = resources.some((resource) => resource.pending)
  const readOnly = waiting || unavailable !== undefined
  useRefreshWhenSettled({
    interval: 5000,
    pending: waiting && workspace !== undefined,
    queryKey: ["workspace-inheritance", workspace?.id, resourceType],
    settled: async (signal) => {
      if (!workspace) return false
      const result = await listWorkspaceInheritedResources({
        ...browserCall({ organizationId: workspace.organizationId }, signal),
        path: { workspaceId: workspace.id, resourceType },
      })
      if (result.error) throw new Error(result.error.message)
      return !result.data.resources.some((resource) => resource.pending)
    },
  })

  const sorting: SortingState = [{ id: sortBy, desc: sortOrder === "desc" }]
  const { onSortingChange } = useServerSorting({
    fields: { name: "name", status: "status" } satisfies Record<
      string,
      InheritedResourceSortByQuery
    >,
    sorting,
  })

  const serverSelected = React.useMemo(
    () => resources.filter((resource) => resource.selected).map((resource) => resource.name),
    [resources]
  )
  const [selected, setSelected] = React.useState(serverSelected)
  const serverSelectedKey = serverSelected.join("\0")
  const [selectedBaselineKey, setSelectedBaselineKey] = React.useState(serverSelectedKey)
  if (selectedBaselineKey !== serverSelectedKey) {
    setSelectedBaselineKey(serverSelectedKey)
    setSelected(serverSelected)
  }
  const [state, formAction, pending] = React.useActionState<
    WorkspaceInheritanceFormState,
    FormData
  >(async (state, formData) => {
    const result = await replaceWorkspaceInheritanceAction(
      orgSlug,
      workspaceSlug,
      resourceType,
      state,
      formData
    )
    if (result.saved) toast.success("Inherited resources updated")
    return result
  }, {})
  const columns = React.useMemo<ColumnDef<AdminTableFeatures, WorkspaceInheritedResource>[]>(() => {
    const displayName = (resource: WorkspaceInheritedResource) =>
      resource.display_name ?? displayNames?.[resource.name] ?? resource.name
    const isLocked = (resource: WorkspaceInheritedResource) =>
      selected.includes(resource.name) &&
      (resource.consumers.length > 0 || Boolean(resource.disabled_reason))
    return [
      {
        id: "selected",
        header: "Use",
        cell: ({ row }) => {
          const resource = row.original
          const checked = selected.includes(resource.name)
          const locked = isLocked(resource)
          const checkbox = (
            <Checkbox
              aria-busy={pending}
              aria-label={`${checked ? "Unselect" : "Select"} ${displayName(resource)}`}
              checked={checked}
              disabled={pending || readOnly || locked}
              onCheckedChange={(next) =>
                setSelected((current) =>
                  next
                    ? [...current, resource.name]
                    : current.filter((name) => name !== resource.name)
                )
              }
            />
          )
          if (!locked || pending) return checkbox
          return (
            <DisabledReason
              reason={
                resource.disabled_reason ?? "Remove all consumers before unselecting this resource."
              }
            >
              {checkbox}
            </DisabledReason>
          )
        },
      },
      {
        id: "name",
        enableSorting: true,
        accessorFn: displayName,
        header: "Name",
        cell: ({ row }) => {
          const resource = row.original
          const description =
            resource.disabled_reason ??
            (isLocked(resource)
              ? "Remove all consumers before unselecting this resource."
              : undefined)
          return (
            <>
              <div className="flex min-w-0 items-center gap-2">
                {icons[resource.name]}
                <div className="font-medium break-all">{displayName(resource)}</div>
              </div>
              {description ? (
                <p className="mt-1 text-xs text-muted-foreground">{description}</p>
              ) : null}
            </>
          )
        },
      },
      {
        id: "source",
        accessorFn: () => "Organization",
        header: "Source",
        cell: () => <span className="text-muted-foreground">Organization</span>,
      },
      {
        accessorKey: "status",
        enableSorting: true,
        header: "Readiness",
        cell: ({ row }) =>
          row.original.pending ? (
            <Status status="running" label={row.original.selected ? "Adding" : "Removing"} />
          ) : (
            <Status {...statuses.resource[row.original.status]} message={row.original.message} />
          ),
      },
      {
        id: "consumers",
        accessorFn: (resource) => resource.consumers.length,
        header: "Consumers",
        cell: ({ row }) =>
          row.original.consumers.length === 0 ? (
            <span className="text-muted-foreground">_</span>
          ) : (
            <ul className="flex flex-wrap gap-1.5">
              {row.original.consumers.map((consumer) => {
                let pathname = `/orgs/${orgSlug}/workspaces/${workspaceSlug}`
                let query: { agent?: string } | undefined
                switch (consumer.kind) {
                  case "Agent":
                    pathname = `${pathname}/sessions/new`
                    query = { agent: consumer.name }
                    break
                  case "Sandbox":
                    pathname = `${pathname}/sandboxes/update/${encodeURIComponent(consumer.name)}`
                    break
                  case "Inference Pool":
                    pathname = `${pathname}/inference/pools`
                    break
                  case "Guardrail Policy":
                    pathname = `${pathname}/guardrails/policies/${encodeURIComponent(consumer.name)}`
                    break
                  case "External Agent":
                    pathname = `${pathname}/external-agents`
                    break
                }
                return (
                  <li key={`${consumer.kind}:${consumer.name}`}>
                    <Link className="hover:underline" href={{ pathname, query }}>
                      {consumer.kind} / {consumer.name}
                    </Link>
                  </li>
                )
              })}
            </ul>
          ),
      },
    ]
  }, [displayNames, icons, orgSlug, pending, readOnly, selected, workspaceSlug])
  const table = useTable({
    data: resources,
    columns,
    features: adminTableFeatures,
    manualSorting: true,
    onSortingChange,
    state: { sorting },
  })

  return (
    <form action={formAction} className="flex min-w-0 flex-col gap-4">
      {selected.map((name) => (
        <input key={name} name="names" type="hidden" value={name} />
      ))}
      {state.error ? (
        <Alert className="px-4 md:px-6" variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertTitle>Selection could not be saved</AlertTitle>
          <AlertDescription>{state.error}</AlertDescription>
        </Alert>
      ) : null}
      {readOnly ? (
        <Alert className="px-4 md:px-6">
          <CircleAlert aria-hidden="true" />
          <AlertTitle>
            {unavailable ? "Showing the last known selection" : "Waiting for the cluster"}
          </AlertTitle>
          <AlertDescription>
            {unavailable ??
              "The last change is saved and will finish once the cluster confirms it. You can make another change after that."}
          </AlertDescription>
        </Alert>
      ) : null}
      <AdminDataGrid
        ariaLabel={`Inherited organization ${label}`}
        emptyState={
          <AdministrationState
            description={`The organization has no ${label} this workspace can inherit.`}
            kind="empty"
            title={`No ${label}`}
          />
        }
        layout={layout}
        loading={!props.resources}
        rows={resources}
        table={table}
      />
      {!props.resources || resources.length ? (
        <div className="flex justify-end px-4 pb-6 md:px-6">
          {props.resources ? (
            <LoadingButton
              disabled={readOnly}
              pending={pending}
              pendingLabel="Saving..."
              type="submit"
            >
              <ListTree data-icon="inline-start" />
              Save inheritance
            </LoadingButton>
          ) : (
            <Skeleton className="h-8 w-40" />
          )}
        </div>
      ) : null}
    </form>
  )
}
