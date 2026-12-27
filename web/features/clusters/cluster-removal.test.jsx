import { expect, mock, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { TooltipProvider } from "@/components/ui/tooltip"

const action = async () => ({})
const dialog = mock(() => null)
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

test("a cluster in use explains what comes first", () => {
  const html = render({ dependencies: { ...none, workspaces: 1, pending_credentials: 2 } })
  expect(html).toContain("Delete its workspaces first")
  expect(html).toContain("1 workspace<")
  expect(html).toContain("2 credentials waiting for the cluster")
  expect(html).toMatch(/disabled=""[^>]*>.*Delete cluster/)
})

test("abandoning is offered only for a cluster that joined and is not connected", () => {
  expect(render()).not.toContain("Abandon")
  expect(render({ connection: "disconnected" })).toContain("Abandon")
  expect(render({ connection: "never_connected", joined: false })).not.toContain("Abandon")
})

test("a pending deletion shows what it waits for", () => {
  const removal = { state: "pending", requested_at: at, message: "Rejoin this cluster." }
  const html = render({ connection: "disconnected", removal })
  expect(html).toContain("Rejoin this cluster.")
  expect(html).not.toContain("Delete cluster")
  expect(html).toContain("Abandon")
})

test("only a confirmed removal reads as one", () => {
  const abandoned = render({
    connection: "disconnected",
    removal: { state: "abandoned", requested_at: at, finished_at: at },
  })
  expect(abandoned).toContain("not verified")
  expect(abandoned).not.toContain("confirmed the removal")
  expect(abandoned).not.toContain("<button")
  const deleted = render({ removal: { state: "deleted", requested_at: at, finished_at: at } })
  expect(deleted).toContain("confirmed the removal")
  expect(deleted).not.toContain("<button")
  const unjoined = render({
    joined: false,
    connection: "never_connected",
    removal: { state: "deleted", requested_at: at, finished_at: at },
  })
  expect(unjoined).toContain("Registration deleted")
  expect(unjoined).toContain("never joined")
  expect(unjoined).not.toContain("confirmed the removal")
  expect(unjoined).not.toContain("uninstall")
})
