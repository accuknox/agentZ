import { Suspense } from "react"
import type { Route } from "next"
import { RouteTabs } from "@/components/route-tabs"
import { Skeleton } from "@/components/ui/skeleton"

export default function WorkspaceInheritanceLayout({
  children,
  params,
}: LayoutProps<"/orgs/[orgSlug]/workspaces/manage/[workspaceSlug]/inherited">) {
  return (
    <div className="flex min-w-0 flex-col gap-6 pb-6">
      <div className="px-4 md:px-6">
        <Suspense fallback={<Skeleton className="h-8 w-[52rem] max-w-full rounded-lg" />}>
          {params.then(({ orgSlug, workspaceSlug }) => {
            const root = `/orgs/${orgSlug}/workspaces/manage/${workspaceSlug}/inherited`
            return (
              <RouteTabs
                label="Inherited resource types"
                tabs={[
                  { href: `${root}/guardrail-policies` as Route, label: "Guardrail policies" },
                  { href: `${root}/guardrail-providers` as Route, label: "Guardrail providers" },
                  { href: `${root}/skills` as Route, label: "Skills" },
                  { href: `${root}/sandboxes` as Route, label: "Sandboxes" },
                  { href: `${root}/mcp-connections` as Route, label: "MCP Connections" },
                  { href: `${root}/inference-providers` as Route, label: "Inference Providers" },
                ]}
              />
            )
          })}
        </Suspense>
      </div>
      {children}
    </div>
  )
}
