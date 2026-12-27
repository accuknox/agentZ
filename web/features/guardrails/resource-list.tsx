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
  CircleX,
} from "lucide-react"
import { toast } from "sonner"
import {
  listGuardrailConnections,
  listGuardrailPolicies,
  type GuardrailConnection,
  type GuardrailPolicy,
} from "@/lib/gateway/client"
import { browserCall } from "@/lib/gateway/call"
import { useRefreshWhenSettled } from "@/hooks/use-refresh-when-settled"
import { GuardrailSheetSkeleton } from "./guardrail-sheet-skeleton"
import dynamic from "next/dynamic"
import {
  cancelGuardrailCredentialAction,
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
import { FeatureButton, UnsupportedReason } from "@/components/cluster-features"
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
import { RelativeDateTime } from "@/components/ui/table"
import { CredentialProgress } from "@/features/credentials/credential-progress"
import type { GuardrailSummary } from "@/lib/gateway/client"
import { GuardrailProviderIcon, guardrailProviderLabels } from "./provider-shared"
import { hasSettled } from "./pending"
import { useAttempt } from "@/hooks/use-attempt"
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
          <FeatureButton
            requires="Guardrails"
            disabled={!page}
            onClick={() => setEditor({})}
            type="button"
          >
            <Plus />
            New policy
          </FeatureButton>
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
          revision={deleting.revision}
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
  const [canceling, setCanceling] = useState<GuardrailConnection>()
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
          <div className="flex flex-col gap-1">
            {row.original.revision ? (
              <Status
                {...statuses.guardrail[row.original.status.state]}
                message={row.original.status.message}
              />
            ) : null}
            <CredentialProgress credential={row.original.credential} />
          </div>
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
            onCancelCredential={
              row.original.credential?.can_cancel ? () => setCanceling(row.original) : undefined
            }
          />
        ),
      }),
    ]),
  })
  return (
    <>
      {canCreate ? (
        <div className="flex justify-end px-4 md:px-6">
          <FeatureButton
            requires="Guardrails"
            disabled={!connections}
            onClick={() => setEditor({})}
            type="button"
          >
            <Plus />
            New provider
          </FeatureButton>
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
          status: { minWidth: 160, width: 160 },
          actions: { minWidth: 64, width: 64, align: "end" },
        }}
        loading={!connections}
        onRowActivate={(connection) => {
          // A provider without a revision exists only as a saved credential.
          if (connection.revision) setEditor({ connection })
        }}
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
          revision={deleting.revision}
          scope={scope}
          onClose={() => setDeleting(undefined)}
        />
      ) : null}
      {canceling ? (
        <CancelCredential
          connection={canceling}
          scope={scope}
          onClose={() => setCanceling(undefined)}
        />
      ) : null}
    </>
  )
}

type DeleteGuardrailProps = {
  kind: "provider" | "policy"
  name: string
  label: string
  revision: string
  scope: GuardrailActionScope
  onClose: () => void
}

function DeleteGuardrail(props: DeleteGuardrailProps) {
  const { kind, name, label, revision, scope, onClose } = props

  const attempt = useAttempt()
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
            {scope.cluster
              ? ` If ${scope.cluster.name} is disconnected, it keeps using this ${kind} until it reconnects.`
              : null}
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
                const remove =
                  kind === "provider"
                    ? deleteGuardrailConnectionAction
                    : deleteGuardrailPolicyAction
                const result = await remove(scope, name, {
                  operation: attempt(revision),
                  revision,
                }).catch(() => undefined)
                if (!result) {
                  setError("Deletion unconfirmed. Try again to check whether it was saved.")
                  return
                }
                if (result.error) {
                  setError(result.error.message)
                  return
                }
                toast.success(
                  `${kind === "provider" ? "Provider" : "Policy"} ${scope.cluster ? "deletion requested" : "deleted"}`
                )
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

function CancelCredential({
  connection,
  scope,
  onClose,
}: {
  connection: GuardrailConnection
  scope: GuardrailActionScope
  onClose: () => void
}) {
  const router = useRouter()
  const [pending, startTransition] = useTransition()
  const [error, setError] = useState("")
  const creates = !connection.revision
  return (
    <Dialog open onOpenChange={(open) => open || pending || onClose()}>
      <DialogContent>
        <DialogHeader className="min-w-0">
          <DialogTitle className="pr-6 leading-snug break-words">
            Cancel the saved credentials for {connection.displayName}?
          </DialogTitle>
          <DialogDescription>
            {creates
              ? "The provider is not created."
              : "The provider keeps the credentials it already uses."}{" "}
            If {scope.cluster?.name} already uses the saved credentials, they stay in use.
          </DialogDescription>
        </DialogHeader>
        {error ? (
          <Alert variant="destructive">
            <CircleAlert aria-hidden="true" />
            <AlertTitle>Could not cancel</AlertTitle>
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        ) : null}
        <DialogFooter>
          <Button disabled={pending} onClick={onClose} type="button" variant="outline">
            Keep
          </Button>
          <Button
            disabled={pending}
            onClick={() =>
              startTransition(async () => {
                const result = await cancelGuardrailCredentialAction(
                  scope,
                  creates ? undefined : connection.name,
                  connection.credential?.id ?? ""
                ).catch(() => undefined)
                if (!result || result.error) {
                  setError(result?.error.message ?? "The response was lost. Try again.")
                  return
                }
                toast.success("Cancellation requested")
                router.refresh()
                onClose()
              })
            }
            type="button"
            variant="destructive"
          >
            Cancel credentials
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** Shows what the cluster last confirmed while its live configuration is unavailable. */
export function GuardrailSummaries({
  clusterName,
  summaries,
}: {
  clusterName: string
  summaries: GuardrailSummary[]
}) {
  return (
    <section className="space-y-4 px-4 md:px-6">
      <p className="text-sm text-muted-foreground" role="status">
        <UnsupportedReason feature="Guardrails">{clusterName} cannot be reached.</UnsupportedReason>{" "}
        It keeps enforcing its own policies. This is the status it last confirmed.
      </p>
      <ul className="divide-y">
        {summaries.map((item) => (
          <li key={item.name} className="flex items-center gap-4 py-3 text-sm">
            <span className="min-w-0 flex-1 truncate font-medium">{item.name}</span>
            <span>{item.state}</span>
            <RelativeDateTime value={item.confirmed_at} />
          </li>
        ))}
      </ul>
    </section>
  )
}

export function GuardrailRolloutRefresh({
  pendingConnections,
  pendingPolicies,
  scope,
}: {
  pendingConnections: string[]
  pendingPolicies: string[]
  scope: GuardrailActionScope
}) {
  const pending = pendingConnections.length > 0 || pendingPolicies.length > 0
  useRefreshWhenSettled({
    interval: 3000,
    pending,
    queryKey: [
      "guardrail-rollout",
      scope.workspaceId,
      scope.installationId,
      pendingConnections,
      pendingPolicies,
    ],
    settled: async (signal) => {
      const options = browserCall(scope, signal)
      const [connectionResult, policyResult] = await Promise.all([
        pendingConnections.length ? listGuardrailConnections(options) : undefined,
        pendingPolicies.length ? listGuardrailPolicies(options) : undefined,
      ])
      const error = connectionResult?.error ?? policyResult?.error
      if (error) throw new Error(error.message)
      return (
        hasSettled(pendingConnections, connectionResult?.data?.items ?? []) ||
        hasSettled(pendingPolicies, policyResult?.data?.items ?? [])
      )
    },
  })
  return pending ? (
    <p className="px-4 text-sm text-muted-foreground md:px-6" role="status">
      Applying configuration. Status updates automatically.
    </p>
  ) : null
}

function RowActions({
  resource,
  onCancelCredential,
  onEdit,
  onDelete,
}: {
  resource: { displayName: string; canModify: boolean; canDelete: boolean; revision: string }
  onCancelCredential?: () => void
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
            {resource.revision ? (
              <DropdownMenuItem onSelect={onEdit}>
                {resource.canModify ? <Pencil /> : <Eye />}
                {resource.canModify ? "Edit" : "View"}
              </DropdownMenuItem>
            ) : null}
            {onCancelCredential ? (
              <DropdownMenuItem onSelect={onCancelCredential}>
                <CircleX />
                Cancel saved credentials
              </DropdownMenuItem>
            ) : null}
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
