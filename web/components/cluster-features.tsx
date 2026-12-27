"use client"

import type { Route } from "next"
import Link from "next/link"
import { createContext, use, type ComponentProps, type ReactNode } from "react"
import { Info } from "lucide-react"
import { LoadingButton } from "@/components/interior/loading-button"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { DisabledReason } from "@/components/ui/tooltip"
import type { ClusterFeature } from "@/lib/gateway/client"

/** Names of the runtime services that actions in the UI depend on. */
export type Feature =
  | "AgentFiles"
  | "AgentLifecycle"
  | "AgentSecrets"
  | "Authorizations"
  | "Conversations"
  | "Credentials"
  | "Delegations"
  | "Evaluations"
  | "Guardrails"
  | "Inference"
  | "Interactive"
  | "MCPConnections"
  | "Sandboxes"
  | "Skills"
  | "StepFiles"
  | "WorkflowSchedules"
  | "Workflows"

/** What the page's cluster cannot serve. Empty on Hosted, which always supports everything. */
export const UnavailableFeatures = createContext<readonly ClusterFeature[]>([])

/** Gives a page that already knows its cluster's features the same gating as a live workspace. */
export function ClusterFeatures({
  children,
  feature,
  placement,
  unavailable,
}: {
  children: ReactNode
  /** The feature this page manages. */
  feature: Feature
  placement?: string
  unavailable: ClusterFeature[]
}) {
  return (
    <UnavailableFeatures value={unavailable}>
      {placement ? (
        <FeaturesNotice
          features={unavailable.filter(({ name }) => name === feature)}
          placement={placement}
        />
      ) : null}
      {children}
    </UnavailableFeatures>
  )
}

/** Returns why the page's cluster cannot serve one of the features, or undefined if it can. */
export function useUnsupported(...features: Feature[]) {
  const missing = use(UnavailableFeatures).find(({ name }) => features.some((it) => it === name))
  return missing && explain(missing)
}

function explain({ guidance, label }: ClusterFeature) {
  return guidance ?? `This worker version does not support ${label}.`
}

/** A button that stays visible but explains itself when the cluster cannot serve its action. */
export function FeatureButton({
  children,
  disabled,
  href,
  pending,
  pendingLabel,
  requires,
  ...props
}: Omit<ComponentProps<typeof Button>, "asChild"> & {
  href?: Route
  pending?: boolean
  pendingLabel?: ReactNode
  requires: Feature | Feature[]
}) {
  const reason = useUnsupported(...[requires].flat())
  if (href && !reason)
    return (
      <Button {...props} asChild>
        <Link href={href}>{children}</Link>
      </Button>
    )
  const action = { ...props, children, disabled: disabled || reason !== undefined }
  return (
    <DisabledReason reason={reason}>
      {pending === undefined ? (
        <Button {...action} />
      ) : (
        <LoadingButton {...action} pending={pending} pendingLabel={pendingLabel} />
      )}
    </DisabledReason>
  )
}

/** Shows why a feature is unsupported, or else the children. */
export function UnsupportedReason({
  children,
  feature,
}: {
  children: ReactNode
  feature: Feature
}) {
  return useUnsupported(feature) ?? children
}

export function FeaturesNotice({
  features,
  placement,
}: {
  features: ClusterFeature[]
  placement: string
}) {
  if (features.length === 0) return null
  return (
    <div className="px-4 pt-4 md:px-6">
      <Alert variant="info">
        <Info aria-hidden="true" />
        <AlertTitle>Some features are unavailable on {placement}</AlertTitle>
        <AlertDescription>
          <ul className="list-disc pl-5">
            {features.map((feature) => (
              <li key={feature.name}>{explain(feature)}</li>
            ))}
          </ul>
          <p className="mt-2">Everything else keeps working.</p>
        </AlertDescription>
      </Alert>
    </div>
  )
}
