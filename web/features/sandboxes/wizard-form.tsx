import { createPrivateSandboxFormSchema, createSandboxFormSchema } from "@/lib/validation/sandbox"
import {
  type GuardrailAssignment,
  type SandboxInference,
  type ResourceReference,
} from "@/lib/gateway/client"
import { LoadingButton } from "@/components/interior/loading-button"
import { defineStepper } from "@stepperize/react"
import {
  ArrowLeft,
  ArrowRight,
  Box,
  Brain,
  Cable,
  Globe2,
  ScrollText,
  BrickWallShield,
  PackageSearch as PackageSearchIcon,
} from "lucide-react"
import * as React from "react"
import { Button } from "@/components/ui/button"
import * as z from "zod"

export type SandboxWizardMode = "create" | "update"

export const nameHints = {
  create: "Lowercase letters, numbers, and hyphens only. Max 32 characters.",
  update: "Sandbox name cannot be changed.",
} satisfies Record<SandboxWizardMode, string>

export const identitySchema = createSandboxFormSchema.pick({ name: true })
export const allowedHostsStepSchema = createSandboxFormSchema.pick({ allowedHosts: true })
export const privateHostsStepSchema = createPrivateSandboxFormSchema.pick({ allowedHosts: true })
export const packageStepSchema = z.object({
  packages: z.array(
    z.string({ error: "Package name is required" }).min(1, "Package name is required"),
    { error: "Packages must be a list" }
  ),
})

export const mcpStepSchema = createSandboxFormSchema.pick({ mcpConnectionRefs: true })
export const skillsStepSchema = createSandboxFormSchema.pick({ skills: true })
export type SandboxIdentity = z.infer<typeof identitySchema>
export type SelectedMcpConnectionRef = McpStepValues["mcpConnectionRefs"][number]
export type SelectedMcpTool = SelectedMcpConnectionRef["tools"][number]
export type PackageStepValues = z.infer<typeof packageStepSchema>
export type McpStepValues = z.infer<typeof mcpStepSchema>
export type SkillsStepValues = z.infer<typeof skillsStepSchema>
export type AllowedHostsStepValues = z.infer<typeof allowedHostsStepSchema>

export type SandboxWizardData = {
  guardrails: GuardrailAssignment
  identity?: SandboxIdentity
  packages: string[]
  mcps: SelectedMcpConnectionRef[]
  skills: ResourceReference[]
  inference?: InferenceDraft
  allowedHosts: AllowedHostsDraft
}

// Only chat models can be the default, so a selection of non-chat models has none yet.
export type InferenceDraft =
  SandboxInference | (Omit<SandboxInference, "default_model"> & { default_model?: undefined })

export type AllowedHostsDraft = AllowedHostsStepValues & {
  draft: string
}

export const formIdByStep = {
  identity: "sandbox-form-identity",
  packages: "sandbox-form-packages",
  mcps: "sandbox-form-mcps",
  skills: "sandbox-form-skills",
  models: "sandbox-form-models",
  guardrails: "sandbox-form-guardrails",
  allowedHosts: "sandbox-form-allowed-hosts",
} as const

type StepId = (typeof steps)[number]["id"]

export type NavigationRequest = { kind: "prev" } | { kind: "step"; step: StepId; index: number }

export const steps = [
  {
    id: "identity",
    title: "Identity",
    icon: Box,
  },
  {
    id: "packages",
    title: "Packages",
    icon: PackageSearchIcon,
  },
  {
    id: "mcps",
    title: "MCP",
    icon: Cable,
  },
  {
    id: "skills",
    title: "Skills",
    icon: ScrollText,
  },
  {
    id: "models",
    title: "Models",
    icon: Brain,
  },
  {
    id: "guardrails",
    title: "Guardrails",
    icon: BrickWallShield,
  },
  {
    id: "allowedHosts",
    title: "Allowed hosts",
    icon: Globe2,
  },
] as const

export const { Stepper } = defineStepper(steps)

export const WizardNavigation = React.createContext<{
  onPrev?: () => void
  onAdvanceAction: () => void
} | null>(null)
export function StepNavigation({ pending, disabled }: { pending: boolean; disabled?: boolean }) {
  const { onPrev, onAdvanceAction } = React.use(WizardNavigation)!
  return (
    <StepActions>
      {onPrev && (
        <Button type="button" variant="secondary" onClick={onPrev}>
          <ArrowLeft data-icon="inline-start" />
          Previous
        </Button>
      )}
      <LoadingButton pending={pending} type="submit" onClick={onAdvanceAction} disabled={disabled}>
        Next
        <ArrowRight data-icon="inline-end" />
      </LoadingButton>
    </StepActions>
  )
}
export function StepActions({ children }: { children: React.ReactNode }) {
  return <div className="mt-auto flex flex-wrap justify-end gap-3 pt-4 pb-2">{children}</div>
}
