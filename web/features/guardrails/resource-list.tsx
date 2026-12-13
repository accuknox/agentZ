"use client"

import { Suspense, type ComponentProps, useState, useTransition } from "react"
import { useRouter } from "next/navigation"
import { createColumnHelper, useTable } from "@tanstack/react-table"
import {
  Eye,
  LockKeyhole,
  MoreHorizontal,
  Pencil,
  Plus,
  BrickWallShield,
  Trash2,
  CircleAlert,
} from "lucide-react"
import { toast } from "sonner"
import {
  listGuardrailConnections,
  listGuardrailPolicies,
  type GuardrailConnection,
  type GuardrailPolicy,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { useRefreshWhenSettled } from "@/hooks/use-refresh-when-settled"
import { GuardrailSheetSkeleton } from "./guardrail-sheet-skeleton"
import dynamic from "next/dynamic"
import {
  deleteGuardrailConnectionAction,
  deleteGuardrailPolicyAction,
  type GuardrailActionScope,
} from "@/features/guardrails/actions"
import {
  AdminDataGrid,
  adminTableFeatures,
  type AdminTableFeatures,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Badge } from "@/components/ui/badge"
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
import { Status, statuses } from "@/components/status"
import { GuardrailProviderIcon, guardrailProviderLabels } from "./provider-shared"
const LazyPolicyEditor = dynamic(() => import("./policy-editor").then((m) => m.PolicyEditor))
const ConnectionSheet = dynamic(() => import("./connection-sheet").then((m) => m.ConnectionSheet))

export function PolicyEditor(props: ComponentProps<typeof LazyPolicyEditor>) {
  return (
    <Suspense
      fallback={
        <GuardrailSheetSkeleton
          policy
          editing={!!props.policy}
          readOnly={props.policy && !props.policy.canModify}
          mandatory={props.policy?.mandatory}
          onClose={props.onCancel}
          basePath={props.basePath}
        />
      }
    >
      <LazyPolicyEditor {...props} />
    </Suspense>
  )
}

const policyColumn = createColumnHelper<AdminTableFeatures, GuardrailPolicy>()
const connectionColumn = createColumnHelper<AdminTableFeatures, GuardrailConnection>()

type GuardrailPolicyListProps = {
  canCreate: boolean
  canCreateConnection: boolean
  page?: { connections: GuardrailConnection[]; policies: GuardrailPolicy[] }
  scope: GuardrailActionScope
}

/** Without a page, the grid holds its loading layout. */
export function GuardrailPolicyList(props: GuardrailPolicyListProps) {
  "use no memo"
  const { canCreate, canCreateConnection, page, scope } = props
  const connections = page?.connections ?? []
  const policies = page?.policies ?? []

  const [editor, setEditor] = useState<{ policy?: GuardrailPolicy }>()
  const [deleting, setDeleting] = useState<GuardrailPolicy>()
  const table = useTable({
    data: policies,
    features: adminTableFeatures,
    columns: policyColumn.columns([
      policyColumn.accessor("displayName", {
        header: "Name",
        cell: ({ row }) => (
          <div className="flex min-w-0 items-center gap-2">
            <BrickWallShield aria-hidden className="size-4 shrink-0 text-muted-foreground" />
            <span className="min-w-0 truncate font-medium">{row.original.displayName}</span>
            {scope.workspaceId !== undefined && row.original.scope === "Organisation" ? (
              <Badge variant="secondary">Organization</Badge>
            ) : null}
            {row.original.mandatory ? (
              <Badge variant="secondary">
                <LockKeyhole aria-hidden data-icon="inline-start" />
                Required
              </Badge>
            ) : null}
          </div>
        ),
      }),
      policyColumn.accessor("description", {
        header: "Description",
        cell: ({ getValue }) => (
          <span className="block truncate text-muted-foreground" title={getValue()}>
            {getValue() || "—"}
          </span>
        ),
      }),
      policyColumn.accessor("checks", {
        header: "Checks",
        cell: ({ row }) => (
          <span className="tabular-nums">
            {row.original.checks.filter((check) => check.phase === "input").length} input ·{" "}
            {row.original.checks.filter((check) => check.phase === "output").length} output
          </span>
        ),
      }),
      policyColumn.accessor("status", {
        header: "Status",
        cell: ({ row }) => (
          <Status
            {...statuses.guardrail[row.original.status.state]}
            message={row.original.status.message}
          />
        ),
      }),
      policyColumn.display({
        id: "actions",
        header: "",
        cell: ({ row }) => (
          <RowActions
            resource={row.original}
            onEdit={() => setEditor({ policy: row.original })}
            onDelete={() => setDeleting(row.original)}
          />
        ),
      }),
    ]),
  })
  return (
    <>
      {canCreate ? (
        <div className="flex justify-end px-4 md:px-6">
          <Button disabled={!page} onClick={() => setEditor({})} type="button">
            <Plus />
            New policy
          </Button>
        </div>
      ) : null}
      <AdminDataGrid
        ariaLabel="Guardrail policies"
        emptyState={
          <AdministrationState
            icon={BrickWallShield}
            kind={canCreate ? "welcome" : "empty"}
            title="No guardrail policies"
            description="Choose which checks to run on agent requests and responses."
          />
        }
        layout={{
          displayName: { minWidth: 256, contentMaxWidth: 400 },
          description: { minWidth: 200, contentMaxWidth: 320, hiddenBelow: "@4xl" },
          checks: { minWidth: 160, width: 160 },
          status: { minWidth: 128, width: 128 },
          actions: { minWidth: 64, width: 64, align: "end" },
        }}
        loading={!page}
        onRowActivate={(policy) => setEditor({ policy })}
        rowAriaLabel={(policy) => `View ${policy.displayName}`}
        rows={policies}
        table={table}
      />
      {editor ? (
        <PolicyEditor
          canCreateConnection={canCreateConnection}
          connections={connections}
          policy={editor.policy}
          scope={scope}
          onCancel={() => setEditor(undefined)}
          onSaved={() => setEditor(undefined)}
        />
      ) : null}
      {deleting ? (
        <DeleteGuardrail
          name={deleting.name}
          label={deleting.displayName}
          kind="policy"
          scope={scope}
          onClose={() => setDeleting(undefined)}
        />
      ) : null}
    </>
  )
}

type GuardrailConnectionListProps = {
  canCreate: boolean
  connections?: GuardrailConnection[]
  scope: GuardrailActionScope
}

/** Without connections, the grid holds its loading layout. */
export function GuardrailConnectionList(props: GuardrailConnectionListProps) {
  "use no memo"
  const { canCreate, connections, scope } = props
  const rows = connections ?? []

  const [editor, setEditor] = useState<{ connection?: GuardrailConnection }>()
  const [deleting, setDeleting] = useState<GuardrailConnection>()
  const table = useTable({
    data: rows,
    features: adminTableFeatures,
    columns: connectionColumn.columns([
      connectionColumn.accessor("displayName", {
        header: "Name",
        cell: ({ row }) => (
          <div className="flex min-w-0 items-center gap-2">
            <GuardrailProviderIcon provider={row.original.provider} />
            <span className="min-w-0 truncate font-medium">{row.original.displayName}</span>
            {scope.workspaceId !== undefined && row.original.scope === "Organisation" ? (
              <Badge variant="secondary">Organization</Badge>
            ) : null}
          </div>
        ),
      }),
      connectionColumn.accessor("description", {
        header: "Description",
        cell: ({ getValue }) => (
          <span className="block truncate text-muted-foreground" title={getValue()}>
            {getValue() || "—"}
          </span>
        ),
      }),
      connectionColumn.accessor("provider", {
        header: "Service",
        cell: ({ row }) => guardrailProviderLabels[row.original.provider],
      }),
      connectionColumn.accessor("status", {
        header: "Status",
        cell: ({ row }) => (
          <Status
            {...statuses.guardrail[row.original.status.state]}
            message={row.original.status.message}
          />
        ),
      }),
      connectionColumn.display({
        id: "actions",
        header: "",
        cell: ({ row }) => (
          <RowActions
            resource={row.original}
            onEdit={() => setEditor({ connection: row.original })}
            onDelete={() => setDeleting(row.original)}
          />
        ),
      }),
    ]),
  })
  return (
    <>
      {canCreate ? (
        <div className="flex justify-end px-4 md:px-6">
          <Button disabled={!connections} onClick={() => setEditor({})} type="button">
            <Plus />
            New provider
          </Button>
        </div>
      ) : null}
      <AdminDataGrid
        ariaLabel="Guardrail providers"
        emptyState={
          <AdministrationState
            icon={BrickWallShield}
            kind={canCreate ? "welcome" : "empty"}
            title="No guardrail providers"
            description="Connect a provider to use its checks in guardrail policies."
          />
        }
        layout={{
          displayName: { minWidth: 224, contentMaxWidth: 360 },
          description: { minWidth: 200, contentMaxWidth: 320, hiddenBelow: "@4xl" },
          provider: { minWidth: 192, width: 192 },
          status: { minWidth: 128, width: 128 },
          actions: { minWidth: 64, width: 64, align: "end" },
        }}
        loading={!connections}
        onRowActivate={(connection) => setEditor({ connection })}
        rowAriaLabel={(connection) => `View ${connection.displayName}`}
        rows={rows}
        table={table}
      />
      {editor ? (
        <Suspense
          fallback={
            <GuardrailSheetSkeleton
              connection={editor.connection}
              editing={!!editor.connection}
              readOnly={editor.connection && !editor.connection.canModify}
              onClose={() => setEditor(undefined)}
            />
          }
        >
          <ConnectionSheet
            connection={editor.connection}
            scope={scope}
            onClose={() => setEditor(undefined)}
          />
        </Suspense>
      ) : null}
      {deleting ? (
        <DeleteGuardrail
          name={deleting.name}
          label={deleting.displayName}
          kind="provider"
          scope={scope}
          onClose={() => setDeleting(undefined)}
        />
      ) : null}
    </>
  )
}

type DeleteGuardrailProps = {
  kind: "provider" | "policy"
  name: string
  label: string
  scope: GuardrailActionScope
  onClose: () => void
}

function DeleteGuardrail(props: DeleteGuardrailProps) {
  const { kind, name, label, scope, onClose } = props

  const router = useRouter()
  const [pending, startTransition] = useTransition()
  const [error, setError] = useState("")
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !pending) onClose()
      }}
    >
      <DialogContent>
        <DialogHeader className="min-w-0">
          <DialogTitle className="pr-6 leading-snug break-words">Delete {label}?</DialogTitle>
          <DialogDescription>
            Referenced {kind === "provider" ? "providers" : "policies"} cannot be deleted. Remove
            their assignments or references first. This action cannot be undone.
          </DialogDescription>
        </DialogHeader>
        {error ? (
          <Alert variant="destructive">
            <CircleAlert aria-hidden="true" />
            <AlertTitle>Could not delete {kind}</AlertTitle>
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        ) : null}
        <DialogFooter>
          <Button disabled={pending} onClick={onClose} type="button" variant="outline">
            Cancel
          </Button>
          <HoldToConfirm
            pending={pending}
            onConfirm={() =>
              startTransition(async () => {
                const result =
                  kind === "provider"
                    ? await deleteGuardrailConnectionAction(scope, name)
                    : await deleteGuardrailPolicyAction(scope, name)
                if (result.error) {
                  setError(result.error.message)
                  return
                }
                toast.success(`${kind === "provider" ? "Provider" : "Policy"} deleted`)
                router.refresh()
                onClose()
              })
            }
            type="button"
            variant="destructive"
          >
            <Trash2 data-icon="inline-start" />
            Hold to delete
          </HoldToConfirm>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function GuardrailRolloutRefresh({
  pendingConnections,
  pendingPolicies,
  scope,
}: {
  pendingConnections: boolean
  pendingPolicies: boolean
  scope: GuardrailActionScope
}) {
  const pending = pendingConnections || pendingPolicies
  useRefreshWhenSettled({
    interval: 3000,
    pending,
    queryKey: ["guardrail-rollout", scope.workspaceId, pendingConnections, pendingPolicies],
    settled: async (signal) => {
      const options = {
        baseUrl: await getGatewayBaseURL(),
        headers: scope.workspaceId ? { "X-AgentZ-Workspace-ID": scope.workspaceId } : undefined,
        signal,
      }
      const [connectionResult, policyResult] = await Promise.all([
        pendingConnections ? listGuardrailConnections(options) : undefined,
        pendingPolicies ? listGuardrailPolicies(options) : undefined,
      ])
      const error = connectionResult?.error ?? policyResult?.error
      if (error) throw new Error(error.message)
      return (
        !connectionResult?.data?.items.some(isPending) && !policyResult?.data?.items.some(isPending)
      )
    },
  })
  return pending ? (
    <p className="px-4 text-sm text-muted-foreground md:px-6" role="status">
      Applying configuration. Status updates automatically.
    </p>
  ) : null
}

function isPending(resource: GuardrailConnection | GuardrailPolicy) {
  return resource.status.state === "Pending"
}

function RowActions({
  resource,
  onEdit,
  onDelete,
}: {
  resource: { displayName: string; canModify: boolean; canDelete: boolean }
  onEdit: () => void
  onDelete: () => void
}) {
  return (
    <div
      className="flex justify-end"
      onClick={(event) => event.stopPropagation()}
      onKeyDown={(event) => event.stopPropagation()}
    >
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            aria-label={`Actions for ${resource.displayName}`}
            className="size-8"
            size="icon"
            variant="ghost"
          >
            <MoreHorizontal />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuGroup>
            <DropdownMenuItem onSelect={onEdit}>
              {resource.canModify ? <Pencil /> : <Eye />}
              {resource.canModify ? "Edit" : "View"}
            </DropdownMenuItem>
            {resource.canDelete ? (
              <DropdownMenuItem variant="destructive" onSelect={onDelete}>
                <Trash2 />
                Delete
              </DropdownMenuItem>
            ) : null}
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}
