import type { ReactNode } from "react"
import type { Route } from "next"
import { AdministrationPageHeader, type AdministrationPageScope } from "@/components/administration"
import { RouteTabs } from "@/components/route-tabs"
import type { ResourceCapabilities } from "@/lib/gateway/client"

type GuardrailsLayoutProps = {
  basePath: `/orgs/${string}/guardrails`
  canAdminister: boolean
  children: ReactNode
  connectionCapabilities: ResourceCapabilities
  eventCapabilities: ResourceCapabilities
  pageScope: AdministrationPageScope
  policyCapabilities: ResourceCapabilities
  workspaceId?: string
}

export function GuardrailsLayout(props: GuardrailsLayoutProps) {
  const {
    basePath,
    canAdminister,
    children,
    connectionCapabilities,
    eventCapabilities,
    pageScope,
    policyCapabilities,
    workspaceId,
  } = props

  const sections = [
    { label: "Policies", section: "policies", visible: policyCapabilities.read },
    { label: "Providers", section: "providers", visible: connectionCapabilities.read },
    { label: "Events", section: "events", visible: eventCapabilities.read },
    {
      label: "Settings",
      section: "settings",
      visible: !workspaceId && canAdminister && policyCapabilities.read,
    },
  ].filter((tab) => tab.visible)
  // The index route renders the first section, so that tab also owns the bare base path.
  const tabs = sections.map(({ label, section }, index) => ({
    label,
    href: `${basePath}/${section}` as Route,
    activePath: index === 0 ? (basePath as Route) : undefined,
  }))

  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        scope={pageScope}
        tabs={<RouteTabs label="Guardrails" tabs={tabs} />}
        title="Guardrails"
      />
      {children}
    </div>
  )
}
