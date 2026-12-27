import { expect, mock, test } from "bun:test"
import { prerender } from "react-dom/static"

const listSandboxes = mock()
mock.module("@/data/workspaces", () => ({
  resolveWorkspace: async () => ({
    kind: "ready",
    scope: { organization: { id: "org", slug: "acme" } },
    workspace: {
      id: "ws",
      slug: "research",
      type: "general",
      installation_id: "oslo",
      capabilities: { agents: { author: true } },
    },
  }),
}))
mock.module("@/data/agent.queries", () => ({
  listAgentsCachedQuery: async () => ({ agents: [], nextPageToken: "" }),
}))
mock.module("@/data/sandbox.queries", () => ({ listSandboxesCachedQuery: listSandboxes }))
mock.module("@/data/skill.queries", () => ({
  listImmutableSkillsCachedQuery: async () => ({ skills: [], nextPageToken: "" }),
}))
mock.module("@/data/route-memory", () => ({ RememberRoute: () => null }))
mock.module("@/components/administration", () => ({
  AdministrationPageHeader: ({ actions }) => actions,
  AdministrationState: () => null,
}))
mock.module("@/features/agents/actions", () => ({ deleteAgentFormAction() {} }))
mock.module("@/features/agents/agent-dialog", () => ({ AgentDialog: () => "New agent" }))
mock.module("@/features/agents/agent-table", () => ({
  AgentTable: () => null,
  AgentTableSkeleton: () => null,
}))
mock.module("@/features/workspaces/workspace-health", () => ({ WorkspaceLimits: () => null }))
const { default: AgentsPage } =
  await import("@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/page")

async function render(error) {
  listSandboxes.mockResolvedValue({ error, sandboxes: [] })
  const params = Promise.resolve({ orgSlug: "acme", workspaceSlug: "research" })
  const page = <AgentsPage params={params} searchParams={Promise.resolve({})} />
  return new Response((await prerender(page)).prelude).text()
}

// The same error means offline or abandoned, and an abandoned cluster never returns.
test("an unreachable cluster blocks authoring without promising to return", async () => {
  const html = await render({ code: "cluster_unavailable", message: "Cluster unavailable" })
  expect(html).toContain("This cluster cannot be reached.")
  expect(html).not.toContain("New agent")
  expect(html).not.toMatch(/reconnect/)
})

test("an incompatible cluster keeps its guidance", async () => {
  const html = await render({ code: "cluster_incompatible", message: "Upgrade Oslo." })
  expect(html).toContain("Upgrade Oslo. Agents already running there continue.")
})
