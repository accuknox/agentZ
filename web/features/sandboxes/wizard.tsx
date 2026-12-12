"use client"

import dynamic from "next/dynamic"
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

function StepLoading() {
  return <Skeleton role="status" aria-label="Loading step" className="h-24 w-full" />
}

const McpStep = dynamic(() => import("./mcp-step").then((m) => m.McpStep), { loading: StepLoading })
const ModelsStep = dynamic(() => import("./models-step").then((m) => m.ModelsStep), {
  loading: StepLoading,
})
const SkillsStep = dynamic(() => import("./skills-step").then((m) => m.SkillsStep), {
  loading: StepLoading,
})
const GuardrailSelection = dynamic(
  () => import("./guardrail-selection").then((m) => m.GuardrailSelection),
  { loading: StepLoading }
)
const AllowedHostsStep = dynamic(
  () => import("./allowed-hosts-step").then((m) => m.AllowedHostsStep),
  { loading: StepLoading }
)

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
  const pendingNavigationRef = useRef<NavigationRequest | undefined>(undefined)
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
              steps={steps}
              currentIndex={currentIndex}
              currentStepId={currentStepId}
              direction={direction}
              canVisitStepAction={(step, index) => {
                if (index <= currentIndex) {
                  return true
                }
                if (!data.identity) {
                  return false
                }
                // The allowed-hosts step renders and submits the inference
                // draft, so skipping ahead without one crashes the form.
                if (step.id === "allowedHosts") {
                  return Boolean(data.inference?.default_model)
                }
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
                    workspaceId={scope.workspaceId}

                    onNext={(mcps) => advance({ mcps })}
                  />
                ),
                skills: () => (
                  <SkillsStep
                    immutableSkills={immutableSkills}
                    initialNextPageToken={immutableSkillsNextPageToken}
                    initialSkills={data.skills}
                    workspaceId={scope.workspaceId}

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
                      scope={scope}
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
