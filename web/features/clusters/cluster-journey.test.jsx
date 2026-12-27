import { expect, mock, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"

mock.module("./actions", () => ({ setClusterPlacementAction: async () => ({}) }))
const { ClusterJourney } = await import("./cluster-journey")

function render(cluster, canRegister = true) {
  return renderToStaticMarkup(
    <ClusterJourney canRegister={canRegister} orgSlug="org" cluster={cluster} />
  ).replace(/<[^>]+>/g, "")
}

const active = {
  id: "one",
  joined: true,
  enrollment: { state: "active" },
  connection: { state: "connected", readiness: { state: "ready" } },
  encryption_key: { active: { fingerprint: "approved" } },
  placement_enabled: true,
}

test.each([
  ["expired", false, "Invitation expired"],
  ["rejected", false, "Join rejected"],
  ["disconnected", false, "Invitation canceled"],
  ["disconnected", true, "Disconnected"],
])("%s enrollment stops at the invitation", (state, joined, message) => {
  const html = render({ joined, enrollment: { state } })
  expect(html).toContain(message)
  expect(html).not.toContain("Invite complete")
})

test("a worker can lose its connection during setup without losing its invitation milestone", () => {
  const html = render({
    ...active,
    connection: { ...active.connection, state: "disconnected" },
    encryption_key: undefined,
  })
  expect(html).toContain("Worker not connected")
  expect(html).toContain("Invite complete")
  expect(html).not.toContain("Ready complete")
})

test("placement granted early does not bypass key review", () => {
  const html = render({ ...active, encryption_key: { pending: { fingerprint: "new" } } })
  expect(html).toContain("Encryption key not approved")
  expect(html).toContain("Access complete")
  expect(html).not.toContain("Allow new workspaces")
})

test("a configured cluster stays operational across outages and key rotations", () => {
  for (const cluster of [
    active,
    { ...active, connection: { state: "disconnected" } },
    { ...active, encryption_key: { ...active.encryption_key, pending: { fingerprint: "new" } } },
    { ...active, removal: { state: "pending" } },
    { ...active, placement_enabled: false, dependencies: { workspaces: 1 } },
  ]) {
    expect(render(cluster)).not.toContain("Register complete")
  }
  expect(render({ ...active, placement_enabled: false }, false)).not.toContain(
    "Allow new workspaces"
  )
})
