import { beforeEach, expect, mock, test } from "bun:test"
import { prerender } from "react-dom/static"
import { SidebarProvider } from "@/components/ui/sidebar"
import { TooltipProvider } from "@/components/ui/tooltip"

const organization = { id: "org", logo: null, name: "Acme", slug: "acme", superadmin: true }
const organizationSession = {
  activeOrganizationId: "org",
  organizations: [organization],
  session: { user: { name: "P", email: "p@example.test" } },
}
const capabilities = { read: true }
const tenant = {
  byoc_enabled: true,
  mcp_connection_capabilities: capabilities,
  inference_provider_capabilities: capabilities,
  guardrail_policy_capabilities: capabilities,
  guardrail_connection_capabilities: capabilities,
  guardrail_event_capabilities: capabilities,
  sandbox_capabilities: capabilities,
  skill_capabilities: capabilities,
}
const pending = {
  requestedAt: "2026-12-23T10:00:00Z",
  completedAt: null,
  problem: "Waiting for clusters.",
  clusters: [{ id: "oslo", name: "Oslo", outcome: "pending", problem: "" }],
  workspaces: [],
}
let segments, removal, tenantResult, directoryReads

mock.module("server-only", () => ({}))
mock.module("next/navigation", () => ({
  redirect() {},
  usePathname: () => `/orgs/acme/${segments.join("/")}`,
  useRouter: () => ({ push() {}, refresh() {} }),
  useSearchParams: () => new URLSearchParams(),
  useSelectedLayoutSegments: () => segments,
}))
mock.module("@/components/layout/app-shell", () => ({
  AppShell: ({ children, sidebar }) => (
    <>
      {sidebar}
      <main>{children}</main>
    </>
  ),
}))
mock.module("@/components/page-selection", () => ({
  SelectionLink: ({ children, href }) => <a href={href}>{children}</a>,
}))
mock.module("@/components/theme-sync", () => ({ ThemeSync: () => null }))
mock.module("@/data/agent.queries", () => ({ listAllAgentsCachedQuery() {} }))
const hasClusters = mock(async () => true)
mock.module("@/data/clusters", () => ({ hasClusters }))
mock.module("@/data/gateway", () => ({ serverCall() {} }))
mock.module("@/data/organizations", () => ({
  ensureActiveTenant: async () => tenantResult,
  resolveOrganizationSlug: async () => ({ kind: "ready", organization, organizationSession }),
}))
mock.module("@/data/retirement", () => ({ getOrganizationRemoval: async () => removal }))
mock.module("@/data/route-memory", () => ({ missingRoute() {} }))
mock.module("@/data/user-preferences", () => ({
  getCurrentUserPreferences: async () => ({ showTourButton: true }),
}))
mock.module("@/data/workspaces", () => ({
  getWorkspaceDirectory: async () => {
    directoryReads++
    // The gateway client redirects to setup here.
    if (!tenantResult.data?.ready) throw new Error("tenant_not_ready")
    return { directory: { can_create: true, can_enter_organization: true, workspaces: [] } }
  },
}))
mock.module("@/features/sidebar/links", () => ({ SidebarLinks: () => null }))
mock.module("@/features/sidebar/nav-sessions", () => ({ NavSessions: () => null }))
mock.module("@/features/sidebar/user", () => ({
  NavUser: () => null,
  SettingsNavigation: () => null,
}))
mock.module("@/features/sidebar/workspace-navigation", () => ({ WorkspaceNavigation: () => null }))
mock.module("@/features/sidebar/workspace-switcher", () => ({
  WorkspaceSwitcher: ({ scope }) => (scope.canCreateWorkspace ? "Create workspace" : null),
}))
mock.module("@/features/tour/product-tour", () => ({ ProductTour: () => "Tour" }))
mock.module("@/lib/env", () => ({ getEnv: () => ({}) }))
mock.module("@/lib/gateway/auth", () => ({ currentGatewayAuthContext() {} }))
const { default: OrganizationLayout } =
  await import("@/app/(scoped)/orgs/[orgSlug]/(organization)/layout")

beforeEach(() => {
  removal = pending
  tenantResult = { data: { ...tenant, ready: true } }
  hasClusters.mockClear()
  directoryReads = 0
})

async function render(...route) {
  segments = route
  const { prelude } = await prerender(
    <TooltipProvider>
      <SidebarProvider>
        <OrganizationLayout params={Promise.resolve({ orgSlug: "acme" })}>
          Page content
        </OrganizationLayout>
      </SidebarProvider>
    </TooltipProvider>
  )
  return new Response(prelude).text()
}
const links = (html) => [...html.matchAll(/href="([^"]+)"/g)].map(([, href]) => href)

test.each([[["clusters"]], [["clusters", "oslo"]]])(
  "%j stays manageable during deletion",
  async (route) => {
    const html = await render(...route)
    expect(html).toContain("Page content")
    expect(html).toContain("Waiting for clusters.")
  }
)

test.each([
  [[]],
  [["general"]],
  [["teams"]],
  [["workspaces"]],
  [["workspaces", "new"]],
  [["clusters", "new"]],
])("%j offers only progress and clusters during deletion", async (route) => {
  const html = await render(...route)
  expect(html).toContain("Waiting for clusters.")
  for (const text of ["Page content", "Create workspace", "Tour"]) expect(html).not.toContain(text)
  expect(links(html)).toEqual(["/orgs/acme/clusters", "/orgs/acme/clusters/oslo"])
})

test.each([
  ["a Tenant that is not ready", { data: { ...tenant, ready: false } }, null, "is being deleted"],
  [
    "a deleted Tenant",
    { error: { code: "organization_deleted" } },
    pending.requestedAt,
    "was deleted",
  ],
])("%s leaves only the record of the deletion", async (_, result, completedAt, heading) => {
  tenantResult = result
  removal = { ...pending, completedAt }
  const html = await render("clusters")
  expect(html).toContain(`This organization ${heading}`)
  expect(html).not.toContain("Page content")
  expect(links(html)).not.toContain("/orgs/acme/clusters")
  expect(directoryReads).toBe(0)
})

test("other organizations keep every page", async () => {
  removal = undefined
  const html = await render("teams")
  for (const text of ["Page content", "Create workspace", "Tour"]) expect(html).toContain(text)
  expect(links(html)).toContain("/orgs/acme/general")
  expect(directoryReads).toBeGreaterThan(0)
})

test("enabled registration needs no cluster lookup to show the sidebar link", async () => {
  removal = undefined
  const html = await render("clusters")
  expect(links(html)).toContain("/orgs/acme/clusters")
  expect(hasClusters).not.toHaveBeenCalled()
})

test("existing clusters stay accessible when registration is off", async () => {
  removal = undefined
  tenantResult.data.byoc_enabled = false
  const html = await render("clusters")
  expect(links(html)).toContain("/orgs/acme/clusters")
  expect(hasClusters).toHaveBeenCalledWith(organization.id)
})
