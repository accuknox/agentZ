"use client"

import {
  type McpConnectionSummary,
  type GuardrailAssignment,
  type GuardrailPolicy,
  type GuardrailSettings,
  type InferenceProvider,
  type InferencePool,
  type SandboxEnvironment,
  type SandboxInference,
  type ResourceReference,
  type Skill,
} from "@/lib/gateway/client"
import type { UrlObject } from "node:url"
import { useRef, useState } from "react"
import { WizardShell } from "@/components/layout/wizard-shell"
import { Skeleton } from "@/components/ui/skeleton"
import { FieldDescription } from "@/components/ui/field"
import { type SandboxActionScope } from "@/features/sandboxes/actions"
import {
  type SandboxWizardMode,
  nameHints,
  type SelectedMcpConnectionRef,
  type SandboxWizardData,
  formIdByStep,
  type NavigationRequest,
  steps,
  Stepper,
  WizardNavigation,
  StepNavigation,
  StepActions,
} from "./wizard-form"
import { IdentityForm, PackageStep } from "./setup-steps"
import { McpStep } from "./mcp-step"
import { ModelsStep } from "./models-step"
import { SkillsStep } from "./skills-step"
import { GuardrailEnforcement } from "@/features/guardrails/enforcement"
import { GuardrailSelection } from "./guardrail-selection"
import { AllowedHostsStep } from "./allowed-hosts-step"

type SandboxWizardProps = {
  environment?: SandboxEnvironment
  initialGuardrails?: GuardrailAssignment
  guardrailPolicies: GuardrailPolicy[]
  guardrailSettings: GuardrailSettings
  initialName?: string
  initialAllowedHosts?: string[]
  initialMcpConnectionRefs?: SelectedMcpConnectionRef[]
  initialPackages?: string[]
  initialSkills?: ResourceReference[]
  initialInference?: SandboxInference
  immutableSkills: Skill[]
  immutableSkillsNextPageToken: string
  mcpConnections: McpConnectionSummary[]
  mcpConnectionsNextPageToken: string
  inferenceProviders: InferenceProvider[]
  inferencePools: InferencePool[]
  mode: SandboxWizardMode
  providersHref: UrlObject
  scope: SandboxActionScope
}

/** The wizard frame with the first step's fields, while its options load. */
export function SandboxWizardSkeleton({ mode }: { mode: SandboxWizardMode }) {
  return (
    <WizardShell
      canVisitStepAction={() => false}
      currentIndex={0}
      currentStepId="identity"
      direction={1}
      onStepSelectAction={() => {}}
      steps={steps}
    >
      <div
        aria-label="Loading sandbox"
        className="flex min-h-full w-full min-w-0 flex-col gap-5"
        role="status"
      >
        <div className="flex flex-col gap-2">
          <div className="flex h-5 items-center">
            <Skeleton className="h-3.5 w-12" />
          </div>
          <Skeleton className="h-8 w-full" />
          <FieldDescription>{nameHints[mode]}</FieldDescription>
        </div>
        <StepActions>
          <Skeleton className="h-8 w-20" />
        </StepActions>
      </div>
    </WizardShell>
  )
}

export function SandboxWizard({
  environment,
  initialGuardrails = { policies: [] },
  guardrailPolicies,
  guardrailSettings,
  initialAllowedHosts = [],
  initialMcpConnectionRefs = [],
  initialName = "",
  initialPackages = [],
  initialSkills = [],
  initialInference,
  immutableSkills,
  immutableSkillsNextPageToken,
  inferenceProviders,
  inferencePools,
  mcpConnections,
  mcpConnectionsNextPageToken,
  mode,
  providersHref,
  scope,
}: SandboxWizardProps) {
  const [direction, setDirection] = useState(1)
  // A refresh may bring in a newer revision while this draft is still open.
  const [revision] = useState(scope.revision)
  const pendingNavigationRef = useRef<NavigationRequest | undefined>(undefined)
  const [submitted, setSubmitted] = useState<ReadonlySet<string>>(() => new Set())
  const initialIdentity = { name: initialName }
  const [data, setData] = useState<SandboxWizardData>({
    identity: initialName ? initialIdentity : undefined,
    packages: initialPackages,
    mcps: initialMcpConnectionRefs,
    skills: initialSkills,
    inference: initialInference,
    guardrails: initialGuardrails,
    allowedHosts: { allowedHosts: initialAllowedHosts, draft: "" },
  })

  return (
    <Stepper.Root className="flex min-h-0 w-full flex-1" orientation="horizontal">
      {(stepper) => {
        const currentIndex = stepper.index
        const currentStepId = stepper.current.id

        function isComplete(id: (typeof steps)[number]["id"]) {
          if (id === "models" && !data.inference?.default_model) return false
          if (mode === "create") return id !== currentStepId && submitted.has(id)
          // Saved steps are valid until changed. Models and hosts also allow unsubmitted drafts.
          if (id === "allowedHosts") return !data.allowedHosts.draft.trim()
          if (id === "identity") return Boolean(data.identity)
          return true
        }

        const completeNavigation = (request?: NavigationRequest) => {
          if (!request) {
            setDirection(1)
            void stepper.next()
            return
          }

          if (request.kind === "prev") {
            const previous = steps[currentIndex - 1]
            if (!previous) return
            setDirection(-1)
            void stepper.goTo(previous.id)
            return
          }

          setDirection(request.index >= currentIndex ? 1 : -1)
          void stepper.goTo(request.step)
        }

        const requestNavigation = (request: NavigationRequest) => {
          if (request.kind === "step" && request.index === currentIndex) {
            pendingNavigationRef.current = undefined
            return
          }

          if (
            currentStepId === "allowedHosts" ||
            (currentStepId === "models" &&
              (request.kind === "prev" ||
                (request.kind === "step" && request.index < currentIndex)))
          ) {
            pendingNavigationRef.current = undefined
            completeNavigation(request)
            return
          }

          const form = document.getElementById(formIdByStep[currentStepId])
          if (!(form instanceof HTMLFormElement)) {
            // A step still loading has no edits to save, so only going back can skip its submit.
            pendingNavigationRef.current = undefined
            if (request.kind === "prev" || request.index < currentIndex) completeNavigation(request)
            return
          }
          pendingNavigationRef.current = request
          form.requestSubmit()
        }

        const advance = (changes?: Partial<SandboxWizardData>) => {
          if (mode === "create") setSubmitted((previous) => new Set(previous).add(currentStepId))
          if (changes) setData((current) => ({ ...current, ...changes }))
          completeNavigation(pendingNavigationRef.current)
          pendingNavigationRef.current = undefined
        }
        return (
          <WizardNavigation
            value={{
              onPrev: currentIndex ? () => requestNavigation({ kind: "prev" }) : undefined,
              onAdvanceAction: () => {
                pendingNavigationRef.current = undefined
              },
            }}
          >
            <WizardShell
              steps={steps.map((step) => ({ ...step, done: isComplete(step.id) }))}
              currentIndex={currentIndex}
              currentStepId={currentStepId}
              direction={direction}
              canVisitStepAction={(step, index) => {
                if (index <= currentIndex) return true
                if (!data.identity) return false
                // The allowed-hosts step renders and submits the inference
                // draft, so skipping ahead without one crashes the form.
                if (step.id === "allowedHosts") return Boolean(data.inference?.default_model)
                return true
              }}
              onStepSelectAction={(step, index) => {
                requestNavigation({ kind: "step", step: step.id, index })
              }}
            >
              {stepper.match({
                identity: () => (
                  <IdentityForm
                    defaultValues={data.identity ?? initialIdentity}
                    mode={mode}
                    onNext={(identity) => advance({ identity })}
                  />
                ),
                packages: () => (
                  <PackageStep
                    environment={environment}
                    installedPackages={initialPackages}
                    selectedPackages={data.packages}
                    onNext={(packages) => advance({ packages })}
                  />
                ),
                mcps: () => (
                  <McpStep
                    initialMcpConnectionRefs={data.mcps}
                    initialNextPageToken={mcpConnectionsNextPageToken}
                    mcpConnections={mcpConnections}
                    gatewayScope={scope}
                    onNext={(mcps) => advance({ mcps })}
                  />
                ),
                skills: () => (
                  <SkillsStep
                    immutableSkills={immutableSkills}
                    initialNextPageToken={immutableSkillsNextPageToken}
                    initialSkills={data.skills}
                    gatewayScope={scope}
                    onNext={(skills) => advance({ skills })}
                  />
                ),
                models: () => (
                  <ModelsStep
                    inferenceProviders={inferenceProviders}
                    inferencePools={inferencePools}
                    inference={data.inference}
                    providersHref={providersHref}
                    scope={scope}
                    onChangeAction={(inference) => {
                      setData((current) => ({ ...current, inference }))
                    }}
                    onNext={() => advance()}
                  />
                ),
                guardrails: () => (
                  <form
                    id={formIdByStep.guardrails}
                    className="flex min-h-full flex-col gap-5"
                    onSubmit={(event) => {
                      event.preventDefault()
                      advance()
                    }}
                  >
                    <GuardrailSelection
                      assignment={data.guardrails}
                      policies={guardrailPolicies}
                      settings={guardrailSettings}
                      onChange={(guardrails) => setData((current) => ({ ...current, guardrails }))}
                    />
                    {mode === "update" && initialName ? (
                      <GuardrailEnforcement sandbox={initialName} scope={scope} />
                    ) : null}
                    <StepNavigation pending={false} />
                  </form>
                ),
                allowedHosts: () =>
                  data.identity && data.inference?.default_model ? (
                    <AllowedHostsStep
                      guardrails={data.guardrails}
                      identity={data.identity}
                      initialAllowedHosts={data.allowedHosts.allowedHosts}
                      initialDraft={data.allowedHosts.draft}
                      mcpConnectionRefs={data.mcps}
                      packages={data.packages}
                      skills={data.skills}
                      inference={data.inference}
                      mode={mode}
                      scope={{ ...scope, revision }}
                      onAllowedHostsChangeAction={(nextData) => {
                        setData((current) => ({ ...current, allowedHosts: nextData }))
                      }}
                    />
                  ) : null,
              })}
            </WizardShell>
          </WizardNavigation>
        )
      }}
    </Stepper.Root>
  )
}
