import { expect, mock, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { TooltipProvider } from "@/components/ui/tooltip"

const action = async () => ({ success: true })
const dialog = mock(() => null)
const push = mock()
mock.module("next/navigation", () => ({ useRouter: () => ({ push }) }))
mock.module("@/components/confirm-delete-dialog", () => ({ ConfirmDeleteDialog: dialog }))
mock.module("@/features/clusters/actions", () => ({
  abandonClusterAction: action,
  deleteClusterAction: action,
  disconnectClusterAction: action,
  inviteClusterAction: action,
}))
const { ClusterRemoval } = await import("@/features/clusters/cluster-removal")

const none = {
  workspaces: 0,
  deleting_workspaces: 0,
  agents: 0,
  pending_credentials: 0,
  pending_changes: 0,
}
const render = ({ connection = "connected", dependencies = none, joined = true, removal } = {}) =>
  renderToStaticMarkup(
    <TooltipProvider>
      <ClusterRemoval
        cluster={{
          id: "id",
          name: "Oslo",
          connection: { state: connection },
          dependencies,
          joined,
          removal,
        }}
        orgSlug="acme"
      />
    </TooltipProvider>
  )
const at = "2026-12-23T10:00:00Z"

test("only a joined cluster needs to confirm deletion", () => {
  for (const joined of [true, false]) {
    dialog.mockClear()
    const html = render({ joined, connection: joined ? "disconnected" : "never_connected" })
    expect(html).not.toContain("<table")
    const [confirm] = dialog.mock.calls.find(([props]) => props.title === "Delete Oslo?")
    if (joined) {
      expect(html).toContain("removes the organization’s resources")
      expect(confirm.description).toContain("rejoin it to finish")
    } else {
      expect(html).toContain("cancels any unused invitation")
      expect(confirm.description).toContain("does not need to connect")
    }
  }
})

test("a cluster in use lists nonzero resource counts and blocks deletion", () => {
  const html = render({
    dependencies: { ...none, workspaces: 1, agents: 3, pending_credentials: 2 },
  })
  const text = html.replace(/<[^>]+>/g, " ").replace(/ +/g, " ")
  expect(text).toContain("Delete this cluster’s workspaces first")
  expect(text).toContain("Resource Count Workspaces 1 Agents 3 Pending credentials 2")
  expect(text).not.toContain("Pending changes")
  expect(html).toMatch(/disabled=""[^>]*>.*Delete cluster/)
})

test("abandoning is offered only for a cluster that joined and is not connected", () => {
  expect(render()).not.toContain("Abandon")
  expect(render({ connection: "disconnected" })).toContain("Abandon")
  expect(render({ connection: "never_connected", joined: false })).not.toContain("Abandon")
})

test("a pending deletion shows what it waits for", () => {
  const removal = { state: "pending", requested_at: at, message: "Rejoin this cluster." }
  const dependencies = { ...none, deleting_workspaces: 1, pending_changes: 4 }
  const html = render({ connection: "disconnected", removal, dependencies })
  expect(html).toContain("Rejoin this cluster.")
  const text = html.replace(/<[^>]+>/g, " ").replace(/ +/g, " ")
  expect(text).toContain("Workspaces being deleted 1 Pending changes 4")
  expect(html).not.toContain("Delete cluster")
  expect(html).toContain("Abandon")
})

test("deleting from the cluster's settings returns to the cluster list", async () => {
  dialog.mockClear()
  render()
  const [confirm] = dialog.mock.calls.find(([props]) => props.title === "Delete Oslo?")
  await confirm.action()
  expect(push).toHaveBeenCalledWith("/orgs/acme/clusters")
})

test("an abandoned cluster says its cleanup was not verified", () => {
  const abandoned = render({
    connection: "disconnected",
    dependencies: { ...none, workspaces: 1 },
    removal: { state: "abandoned", requested_at: at, finished_at: at },
  })
  expect(abandoned).toContain("not verified")
  expect(abandoned).not.toContain("<table")
  expect(abandoned).not.toContain("<button")
})
