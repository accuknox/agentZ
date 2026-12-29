import { expect, mock, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { prerender } from "react-dom/static"
import { SidebarProvider } from "@/components/ui/sidebar"
import { TooltipProvider } from "@/components/ui/tooltip"

const getCluster = mock()
const action = async () => ({})
mock.module("next/navigation", () => ({
  usePathname: () => "/",
  useRouter: () => ({ push() {}, refresh() {} }),
  useSearchParams: () => new URLSearchParams(),
}))
mock.module("@/components/confirm-delete-dialog", () => ({ ConfirmDeleteDialog: () => null }))
mock.module("@/data/clusters", () => ({
  canRegisterCluster: async () => true,
  listClusters: mock(),
  getCluster,
  getClusterAddresses: async () => [],
}))
mock.module("@/data/route-memory", () => ({ missingRoute() {}, RememberRoute: () => null }))
mock.module("@/features/clusters/actions", () => ({
  abandonClusterAction: action,
  approveClusterEncryptionKeyAction: action,
  deleteClusterAction: action,
  disconnectClusterAction: action,
  inviteClusterAction: action,
  reserveClusterAction: action,
  replaceClusterEncryptionKeyAction: action,
  setClusterPlacementAction: action,
}))
const { default: Clusters } =
  await import("@/app/(scoped)/orgs/[orgSlug]/(organization)/clusters/page")
const { default: Register } =
  await import("@/app/(scoped)/orgs/[orgSlug]/(organization)/clusters/new/page")
const { default: ClusterPage } =
  await import("@/app/(scoped)/orgs/[orgSlug]/(organization)/clusters/[clusterId]/page")
const { LimitsNotice } = await import("@/features/workspaces/workspace-health")

function shell(Page) {
  return renderToStaticMarkup(
    <TooltipProvider>
      <SidebarProvider>
        <Page params={new Promise(() => {})} />
      </SidebarProvider>
    </TooltipProvider>
  )
}

test("the cluster list opens with the summary and table before its organization resolves", () => {
  const html = shell(Clusters)
  expect(html).toContain("Reporting clusters")
  expect(html).toContain("Agent slots")
  expect(html).not.toContain("No clusters")
})

test("registration shows the setup steps without enabling the form before authorization", () => {
  const html = shell(Register)
  expect(html).toContain("Cluster setup")
  expect(html).toContain("Prepare")
  expect(html).toContain("Loading cluster form")
  expect(html).not.toContain("<form")
})

test("cluster details reserve the capacity table without reporting measurements", () => {
  const html = shell(ClusterPage)
  expect(html).toContain("Loading cluster")
  expect(html).toContain("Workflow step capacity")
  expect(html).not.toContain("aria-valuetext")
})

const at = "2026-12-23T10:00:00Z"
const usage = { limit: 5, used: 5 }
const exhausted = [{ code: "agents", message: "All 5 agent slots are in use." }]
const cluster = {
  id: "aa8d77a1-a4dd-4bf8-a205-abc47884d153",
  name: "Oslo",
  created_at: at,
  placement_enabled: true,
  joined: true,
  enrollment: { id: "enrollment", state: "active", expires_at: at },
  availability: { state: "unavailable", code: "removed", message: "Shown as is." },
  connection: {
    state: "connected",
    last_contact_at: at,
    worker_version: "1.2.3",
    update_notice: "An update is waiting.",
    readiness: { state: "ready", observed_at: at, checks: [] },
    features: [{ name: "Workflows", label: "workflows", state: "available" }],
  },
  capacity: {
    observed_at: at,
    agents: { limit: 5, allocated: 5, awake: 2 },
    steps: { running: 0, queued: 0, cpu: usage, memory: usage, subagents: usage, scripts: usage },
    exhausted,
  },
}

async function render(element) {
  const { prelude } = await prerender(<TooltipProvider>{element}</TooltipProvider>)
  return new Response(prelude).text()
}

function renderPage(removal) {
  getCluster.mockResolvedValue({ cluster: { ...cluster, removal } })
  const params = Promise.resolve({ orgSlug: "acme", clusterId: cluster.id })
  return render(
    <SidebarProvider>
      <ClusterPage params={params} />
    </SidebarProvider>
  )
}

const live = ["Readiness", "supported", "An update is waiting.", "Capacity"]

test("an abandoned cluster keeps its history without a live state", async () => {
  const guidance = "Cleanup was not verified"
  const html = await renderPage({ state: "abandoned", requested_at: at, finished_at: at })
  expect(html).toContain(guidance)
  expect(html).toContain("Last contact")
  expect(html).toContain("1.2.3")
  for (const text of [...live, "Shown as is.", "Disconnect", "Rejoin", "Allow new workspaces"])
    expect(html).not.toContain(text)
  const [, content] = html.split('aria-label="Copy installation ID"')
  expect(content).toContain(guidance)
  expect(content).not.toMatch(/<(button|input|form)/)
})

test("a cluster still being deleted keeps its live state", async () => {
  const html = await renderPage({ state: "pending", requested_at: at })
  for (const text of [...live, "Disconnect"]) expect(html).toContain(text)
})

test("a workspace on a removed cluster shows no current limits", async () => {
  const notice = (availability) =>
    render(<LimitsNotice health={{ placement: "Oslo", availability, exhausted }} />)
  expect(await notice({ state: "full", code: "agents" })).toContain("has reached a limit")
  expect(await notice(cluster.availability)).not.toContain("has reached a limit")
})
