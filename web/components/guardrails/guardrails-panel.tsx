"use client"

import { useState, useTransition } from "react"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { toast } from "sonner"
import { Save, CircleAlert } from "lucide-react"
import { authClient } from "@/lib/auth-client"
import type { GuardrailAssignment, GuardrailPolicy, GuardrailSettings } from "@/lib/gateway/client"
import {
  loadApplicationGuardrailsAction,
  loadExternalAgentGuardrailsAction,
  saveApplicationGuardrailsAction,
  saveExternalAgentGuardrailsAction,
} from "@/data/guardrail.actions"
import { SubjectGuardrails } from "@/components/guardrails/subject-guardrails"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { LoadingButton } from "@/components/interior/loading-button"
import { Skeleton } from "@/components/ui/skeleton"
import { Separator } from "@/components/ui/separator"

type GuardrailSubject =
  | { kind: "external-agent"; orgSlug: string; workspaceSlug: string; clientId: string }
  | { kind: "application"; organizationId: string; clientId: string }

type GuardrailData = {
  assignment: GuardrailAssignment
  updatedAt?: string
  policies: GuardrailPolicy[]
  settings: GuardrailSettings
}

type GuardrailsPanelProps = { subject: GuardrailSubject }

/** GuardrailsPanel edits the policies an external agent or application adds to the baseline. */
export function GuardrailsPanel(props: GuardrailsPanelProps) {
  const { subject } = props

  const { data: actor } = authClient.useSession()
  const query = useQuery(
    queryOptions({
      queryKey: ["guardrails", actor?.user.id, subject],
      enabled: actor?.user.id !== undefined,
      queryFn: async () => {
        const result =
          subject.kind === "application"
            ? await loadApplicationGuardrailsAction(subject.organizationId, subject.clientId)
            : await loadExternalAgentGuardrailsAction(
                subject.orgSlug,
                subject.workspaceSlug,
                subject.clientId
              )
        if (result.error || !result.data)
          throw new Error(result.error ?? "Could not load guardrails.")
        return result.data
      },
      retry: false,
      refetchOnWindowFocus: false,
      refetchOnReconnect: false,
    })
  )
  if (query.isPending)
    return (
      <div className="flex flex-col gap-4 p-4" role="status">
        <span className="sr-only">Loading protection settings</span>
        <Skeleton className="h-24" />
        <Skeleton className="h-40" />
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
                  assignment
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
