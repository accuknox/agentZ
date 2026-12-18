import type { Route } from "next"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  type AdministrationPageScope,
} from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import { RouteTabs } from "@/components/route-tabs"
import type { ResourceCapabilities } from "@/lib/gateway/client"

type GuardrailsHeaderProps = {
  basePath: `/orgs/${string}/guardrails`
  canAdminister: boolean
  connectionCapabilities: ResourceCapabilities
  eventCapabilities: ResourceCapabilities
  pageScope: AdministrationPageScope
  policyCapabilities: ResourceCapabilities
  workspaceId?: string
}

export function GuardrailsHeaderSkeleton({ workspace }: { workspace: boolean }) {
  return (
    <AdministrationPageHeaderSkeleton
      scope
      tabs={
        <div className="min-w-0 overflow-hidden">
          <div className="flex h-8 w-fit items-center rounded-lg bg-muted p-[3px]">
            {(workspace
              ? ["Policies", "Providers", "Events"]
              : ["Policies", "Providers", "Events", "Settings"]
            ).map((label) => (
              <Skeleton
                key={label}
                className="flex h-[calc(100%-1px)] flex-1 items-center justify-center rounded-md border border-transparent bg-background/60 px-2.5 py-0.5 text-sm font-medium text-transparent"
                aria-hidden
              >
                {label}
              </Skeleton>
            ))}
          </div>
        </div>
      }
      title="Guardrails"
    />
  )
}

export function GuardrailsHeader(props: GuardrailsHeaderProps) {
  const {
    basePath,
    canAdminister,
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
    <AdministrationPageHeader
      scope={pageScope}
      tabs={<RouteTabs label="Guardrails" tabs={tabs} />}
      title="Guardrails"
    />
  )
}
