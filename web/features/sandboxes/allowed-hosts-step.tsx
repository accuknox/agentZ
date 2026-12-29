import { privateAllowedHostSchema, sandboxAllowedHostSchema } from "@/lib/validation/sandbox"
import {
  type GuardrailAssignment,
  type SandboxInference,
  type ResourceReference,
} from "@/lib/gateway/client"
import { FeatureButton } from "@/components/cluster-features"
import { targetHref } from "@/lib/resource-target"
import { useRouter } from "@bprogress/next/app"
import { zodResolver } from "@hookform/resolvers/zod"
import { ArrowLeft, Box, CircleAlert, Plus, X } from "lucide-react"
import * as React from "react"
import { toast } from "sonner"
import { useForm, useWatch } from "react-hook-form"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field"
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group"
import { saveSandboxAction, type SandboxActionScope } from "@/features/sandboxes/actions"
import type { FormState } from "@/data/types"
import { useAttempt } from "@/hooks/use-attempt"
import {
  type SandboxWizardMode,
  allowedHostsStepSchema,
  privateHostsStepSchema,
  type SandboxIdentity,
  type SelectedMcpConnectionRef,
  type AllowedHostsStepValues,
  type AllowedHostsDraft,
  formIdByStep,
  WizardNavigation,
  StepActions,
} from "./wizard-form"

type AllowedHostsStepProps = {
  guardrails: GuardrailAssignment
  identity: SandboxIdentity
  initialAllowedHosts: string[]
  initialDraft: string
  mcpConnectionRefs: SelectedMcpConnectionRef[]
  packages: string[]
  skills: ResourceReference[]
  inference: SandboxInference
  mode: SandboxWizardMode
  scope: SandboxActionScope
  onAllowedHostsChangeAction: (data: AllowedHostsDraft) => void
}

export function AllowedHostsStep({
  guardrails,
  identity,
  initialAllowedHosts,
  initialDraft,
  mcpConnectionRefs,
  packages,
  skills,
  inference,
  mode,
  scope,
  onAllowedHostsChangeAction,
}: AllowedHostsStepProps) {
  const { onPrev } = React.use(WizardNavigation)!
  const router = useRouter()
  const [draft, setDraft] = React.useState(initialDraft)
  const [draftError, setDraftError] = React.useState<string>()
  const [state, setState] = React.useState<FormState>({})
  const form = useForm<AllowedHostsStepValues>({
    resolver: zodResolver(scope.privateHosts ? privateHostsStepSchema : allowedHostsStepSchema),
    defaultValues: {
      allowedHosts: initialAllowedHosts,
    },
  })
  const submitLabel = mode === "update" ? "Update sandbox" : "Create sandbox"
  const pendingLabel = mode === "update" ? "Updating..." : "Creating..."
  const hosts = useWatch({
    control: form.control,
    name: "allowedHosts",
    defaultValue: initialAllowedHosts,
  })
  const allowedHostsError = form.formState.errors.allowedHosts
  const hostFieldInvalid = Boolean(allowedHostsError) || Boolean(draftError)
  const generalError =
    state.error &&
    (!state.error.errors?.length || state.error.errors.some((error) => !isHostField(error.field)))
      ? state.error
      : undefined

  const hostRejected = (host: string) =>
    Object.values(allowedHostsError?.types ?? {})
      .flat()
      .some((message) => typeof message === "string" && message.startsWith(`${host}: `))

  function setAllowedHostsState(nextHosts: string[], nextDraft: string) {
    form.setValue("allowedHosts", nextHosts, {
      shouldDirty: true,
      shouldValidate: true,
    })
    onAllowedHostsChangeAction({
      allowedHosts: nextHosts,
      draft: nextDraft,
    })
  }

  function addHost() {
    const schema = scope.privateHosts ? privateAllowedHostSchema : sandboxAllowedHostSchema
    const parsed = schema.safeParse(draft)
    if (!parsed.success) {
      setDraftError(parsed.error.issues[0]?.message ?? "Host is invalid")
      return
    }

    const nextHosts = Array.from(new Set([...hosts, parsed.data])).sort()
    setAllowedHostsState(nextHosts, "")
    setDraft("")
    setDraftError(undefined)
    form.clearErrors("allowedHosts")
  }

  const operation = useAttempt()
  const pending = form.formState.isSubmitting
  const submitAction = form.handleSubmit(async ({ allowedHosts }) => {
    if (draft.trim()) {
      setDraftError("Add or clear the host before submitting")
      return
    }
    const values = {
      name: identity.name,
      guardrails,
      packages,
      skills,
      inference,
      mcpConnectionRefs,
      allowedHosts,
    }
    let result: FormState
    try {
      result = await saveSandboxAction(scope, mode, values, operation(values))
    } catch {
      result = {
        error: {
          code: "save_unconfirmed",
          message:
            "Save unconfirmed. Your draft is still here. Retry to check whether it was saved.",
        },
      }
    }
    setState(result)
    const messages = result.error?.errors
      ?.filter((error) => isHostField(error.field))
      .map((error) => error.message)
    if (messages?.length) {
      form.setError("allowedHosts", {
        type: "server",
        message: messages[0],
        types: { server: messages },
      })
    }
    if (result.success) {
      toast.success("Sandbox saved")
      router.push(targetHref(scope.basePath, scope.installationId))
    }
  })
  return (
    <form
      id={formIdByStep.allowedHosts}
      onSubmit={submitAction}
      className="flex min-h-full w-full min-w-0 flex-col gap-5"
      noValidate
    >
      <FieldSet>
        <FieldLegend>Allowed hosts</FieldLegend>
        <FieldDescription className="grid gap-1">
          <span>
            Allow one domain with <code>api.example.com</code>, one level of subdomains with{" "}
            <code>*.example.com</code>, or any depth with <code>**.example.com</code>.
          </span>
          <span>
            For access by IP address only, add a range like <code>203.0.113.0/24</code>.
          </span>
          <span>
            To let agents reach any public site, add <code>0.0.0.0/0</code> for IPv4 or{" "}
            <code>::/0</code> for IPv6.
          </span>
          {scope.privateHosts ? (
            <span>
              This cluster can also reach private names like <code>llm.corp.internal</code>, ranges
              like <code>10.20.0.0/16</code>, and services in the cluster like{" "}
              <code>api.team.svc.cluster.local</code>.
            </span>
          ) : null}
        </FieldDescription>
        <FieldGroup>
          <Field data-invalid={hostFieldInvalid}>
            <FieldLabel htmlFor="sandbox-form-allowed-host">Host</FieldLabel>
            <InputGroup className="h-9">
              <InputGroupInput
                id="sandbox-form-allowed-host"
                value={draft}
                onChange={(event) => {
                  const nextDraft = event.target.value
                  setDraft(nextDraft)
                  setDraftError(undefined)
                  onAllowedHostsChangeAction({
                    allowedHosts: hosts,
                    draft: nextDraft,
                  })
                }}
                onKeyDown={(event) => {
                  if (event.key !== "Enter") return
                  event.preventDefault()
                  addHost()
                }}
                autoFocus
                placeholder="api.github.com"
                autoComplete="off"
                aria-invalid={hostFieldInvalid}
              />
              <InputGroupAddon align="inline-end">
                <InputGroupButton onClick={addHost} aria-label="Add allowed host">
                  <Plus />
                  Add
                </InputGroupButton>
              </InputGroupAddon>
            </InputGroup>
          </Field>
          {hosts.length > 0 ? (
            <div className="flex flex-wrap gap-2">
              {hosts.map((host, index) => (
                <Button
                  key={host}
                  type="button"
                  variant="outline"
                  size="sm"
                  className="max-w-full"
                  aria-label={`Remove ${host}`}
                  aria-invalid={Boolean(allowedHostsError?.[index]) || hostRejected(host)}
                  onClick={() =>
                    setAllowedHostsState(
                      hosts.filter((item) => item !== host),
                      draft
                    )
                  }
                >
                  <span className="min-w-0 truncate">{host}</span>
                  <X data-icon="inline-end" />
                </Button>
              ))}
            </div>
          ) : null}
          {draftError ? <FieldError errors={[{ message: draftError }]} /> : null}
          {allowedHostsError ? (
            <FieldError
              errors={[
                allowedHostsError,
                ...hosts.map((host, index) => {
                  const message = allowedHostsError[index]?.message
                  return message ? { message: `${host}: ${message}` } : undefined
                }),
              ]}
            />
          ) : null}
        </FieldGroup>
      </FieldSet>
      {generalError ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>
            <p className="font-medium">{generalError.message}</p>
            {mode === "update" && generalError.code === "configuration_conflict" ? (
              <a
                className="underline"
                href={targetHref(`${scope.basePath}/update/${identity.name}`, scope.installationId)}
                target="_blank"
                rel="noopener noreferrer"
              >
                Review the latest configuration in a new tab
              </a>
            ) : null}
            {generalError.errors && generalError.errors.length > 0 ? (
              <ul className="mt-2 flex list-disc flex-col gap-1 pl-5">
                {generalError.errors.map((error) => (
                  <li key={`${error.field}-${error.message}`}>
                    {error.field}: {error.message}
                  </li>
                ))}
              </ul>
            ) : null}
          </AlertDescription>
        </Alert>
      ) : null}
      <StepActions>
        <Button type="button" variant="secondary" onClick={onPrev} disabled={pending}>
          <ArrowLeft data-icon="inline-start" />
          Previous
        </Button>
        <FeatureButton requires="Sandboxes" pending={pending} type="submit">
          <Box data-icon="inline-start" />
          {pending ? pendingLabel : submitLabel}
        </FeatureButton>
      </StepActions>
    </form>
  )
}

function isHostField(field: string) {
  return field === "allowed_hosts" || field.startsWith("allowedHosts")
}
