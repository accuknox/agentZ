"use client"

import { useState, useTransition } from "react"
import { queryOptions, skipToken, useQuery } from "@tanstack/react-query"
import { toast } from "sonner"
import { Save, CircleAlert } from "lucide-react"
import { authClient } from "@/lib/auth-client"
import {
  listClusters,
  listGuardrailPolicies,
  getGuardrailSettings,
  type GuardrailAssignment,
  type GuardrailPolicy,
  type GuardrailSettings,
} from "@/lib/gateway/client"
import { ClusterSelect } from "@/components/cluster-select"
import { hostedTarget, isClusterTarget } from "@/lib/resource-target"
import { browserCall, unwrap } from "@/lib/gateway/call"

import {
  saveApplicationGuardrailsAction,
  saveExternalAgentGuardrailsAction,
} from "@/features/guardrails/actions"
import { SubjectGuardrails } from "./subject-guardrails"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { LoadingButton } from "@/components/interior/loading-button"
import { Skeleton } from "@/components/ui/skeleton"
import { Separator } from "@/components/ui/separator"

type GuardrailSubject =
  | {
      kind: "external-agent"
      workspaceId: string
      orgSlug: string
      workspaceSlug: string
      clientId: string
    }
  | { kind: "application"; organizationId: string; clientId: string; installationId?: string }

type GuardrailData = {
  assignment: GuardrailAssignment
  updatedAt?: string
  policies: GuardrailPolicy[]
  settings: GuardrailSettings
}

type GuardrailsPanelProps = { subject: GuardrailSubject }

/** GuardrailsPanel edits the policies an external agent or application adds to the baseline. */
export function GuardrailsPanel({ subject }: GuardrailsPanelProps) {
  const { data: actor } = authClient.useSession()
  const [target, setTarget] = useState(hostedTarget)
  const organizationId = subject.kind === "application" ? subject.organizationId : undefined
  const { data, error } = useQuery(
    queryOptions({
      queryKey: ["guardrail-clusters", actor?.user.id, organizationId],
      queryFn:
        actor && organizationId
          ? ({ signal }) => unwrap(listClusters(browserCall({ organizationId }, signal)))
          : skipToken,
    })
  )
  if (subject.kind !== "application") return <GuardrailEditor subject={subject} />
  const clusters = data?.clusters.filter(isClusterTarget) ?? []
  const missing = target !== hostedTarget && !clusters.some(({ id }) => id === target)
  return (
    <>
      {error && (
        <p role="alert" className="p-4">
          Could not load clusters. Showing Hosted only.
        </p>
      )}
      {clusters.length || missing ? (
        <div className="px-4 pt-4">
          <ClusterSelect clusters={clusters} value={target} onValueChange={setTarget} />
        </div>
      ) : null}
      {missing ? (
        <p role="alert" className="p-4">
          This cluster is no longer available. Choose another target.
        </p>
      ) : (
        <GuardrailEditor
          key={target}
          subject={target === hostedTarget ? subject : { ...subject, installationId: target }}
        />
      )}
    </>
  )
}

function GuardrailEditor(props: GuardrailsPanelProps) {
  const { subject } = props

  const { data: actor } = authClient.useSession()
  const query = useQuery(
    queryOptions({
      queryKey: ["guardrails", actor?.user.id, subject],
      enabled: actor?.user.id !== undefined,
      queryFn: async ({ signal }): Promise<GuardrailData> => {
        const application = subject.kind === "application"
        const call = browserCall(application ? subject : subject.workspaceId, signal)
        const [response, policies, settings] = await Promise.all([
          fetch(`/api/guardrail-assignment?${new URLSearchParams(subject)}`, { signal }),
          listGuardrailPolicies(call),
          application && subject.installationId
            ? { data: { mandatoryPolicies: [] }, error: undefined }
            : getGuardrailSettings(call),
        ])
        if (!response.ok) throw new Error("Guardrails are unavailable for this client.")
        if (policies.error || settings.error)
          throw new Error(policies.error?.message ?? settings.error?.message)
        const { assignment, updatedAt } = await response.json()
        return {
          assignment,
          updatedAt,
          settings: settings.data,
          policies: policies.data.items.filter(
            (policy) => !application || policy.scope === "Organisation"
          ),
        }
      },
      retry: false,
      refetchOnWindowFocus: false,
      refetchOnReconnect: false,
    })
  )
  if (query.isPending)
    return (
      <div className="flex min-w-0 flex-col gap-6 p-4" role="status">
        <span className="sr-only">Loading protection settings</span>
        <div className="flex flex-col gap-2">
          <Skeleton className="h-5 w-20" />
          <Skeleton className="h-8 w-full rounded-lg" />
        </div>
        <Separator className="-mx-4 w-[calc(100%+2rem)]" />
        <div className="flex justify-end">
          <Skeleton className="h-8 w-36" />
        </div>
      </div>
    )
  if (query.error)
    return (
      <div className="p-4">
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertTitle>Guardrail settings unavailable</AlertTitle>
          <AlertDescription>{query.error.message}</AlertDescription>
        </Alert>
      </div>
    )
  return (
    <GuardrailsForm
      {...props}
      data={query.data}
      key={`${subject.clientId}/${query.data.updatedAt ?? "new"}`}
      onSaved={() => void query.refetch()}
    />
  )
}

type GuardrailsFormProps = GuardrailsPanelProps & {
  data: GuardrailData
  onSaved: () => void
}

function GuardrailsForm(props: GuardrailsFormProps) {
  const { data, subject, onSaved } = props

  const [assignment, setAssignment] = useState<GuardrailAssignment>(data.assignment)
  const [error, setError] = useState("")
  const [pending, startTransition] = useTransition()
  const missingPolicy = (assignment.policies ?? []).some(
    (ref) => !data.policies.some((policy) => policy.scope === ref.scope && policy.name === ref.name)
  )
  const missingRequiredPolicy = data.settings.mandatoryPolicies.some(
    (name) =>
      !data.policies.some((policy) => policy.scope === "Organisation" && policy.name === name)
  )
  return (
    <form
      className="flex min-w-0 flex-col gap-6 p-4"
      onSubmit={(event) => {
        event.preventDefault()
        if (missingPolicy || missingRequiredPolicy) return
        setError("")
        startTransition(async () => {
          const result =
            subject.kind === "application"
              ? await saveApplicationGuardrailsAction(
                  subject.organizationId,
                  subject.clientId,
                  assignment,
                  subject.installationId
                )
              : await saveExternalAgentGuardrailsAction(
                  subject.orgSlug,
                  subject.workspaceSlug,
                  subject.clientId,
                  assignment
                )
          if (result.error) {
            setError(result.error)
            return
          }
          toast.success("Guardrails saved. Changes will apply automatically.")
          onSaved()
        })
      }}
    >
      <SubjectGuardrails
        assignment={assignment}
        disabled={pending}
        onChange={setAssignment}
        policies={data.policies}
        settings={data.settings}
      />
      {error ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      ) : null}
      <Separator className="-mx-4 w-[calc(100%+2rem)]" />
      <div className="flex justify-end">
        <LoadingButton
          disabled={missingPolicy || missingRequiredPolicy}
          pending={pending}
          pendingLabel="Saving..."
          type="submit"
        >
          <Save data-icon="inline-start" />
          Save guardrails
        </LoadingButton>
      </div>
    </form>
  )
}
