import { expect, mock, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"

mock.module("@/features/clusters/actions", () => ({
  approveClusterEncryptionKeyAction: async () => ({}),
  replaceClusterEncryptionKeyAction: async () => ({}),
  setClusterPlacementAction: async () => ({}),
}))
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

test("a new registration asks for the prerequisites before the invitation", () => {
  const html = render({ id: "one", joined: false })
  expect(html).toContain("Install the prerequisites")
  expect(html).not.toContain("Prepare complete")
  expect(render({ id: "one", joined: false, enrollment: { state: "pending" } })).toContain(
    "Prepare complete"
  )
})

test("the prepare step lists the addresses the cluster must reach", () => {
  const prepare = (addresses) =>
    renderToStaticMarkup(
      <ClusterJourney addresses={addresses} canRegister orgSlug="org" cluster={{ id: "one" }}>
        <p>invitation</p>
      </ClusterJourney>
    )
  const html = prepare(["clusters.example.com:443", "spire.example.com:443"])
  expect(html).toContain(">clusters.example.com:443</code>")
  expect(html).toContain(">spire.example.com:443</code>")
  expect(prepare([])).not.toContain("Allow outbound access")
})

function step(cluster) {
  return renderToStaticMarkup(
    <ClusterJourney canRegister orgSlug="org" cluster={cluster}>
      <p>dashboard</p>
    </ClusterJourney>
  )
}

test("each setup step replaces the dashboard with the one thing to do", () => {
  const notReady = step({
    ...active,
    connection: {
      state: "connected",
      readiness: {
        state: "not_ready",
        checks: [{ name: "kueue", ready: false, message: "Kueue is not installed." }],
      },
    },
    encryption_key: undefined,
  })
  expect(notReady).toContain("Kueue is not installed.")
  expect(notReady).not.toContain("dashboard")

  const key = step({ ...active, encryption_key: { pending: { fingerprint: "SHA256:offered" } } })
  expect(key).toContain("SHA256:offered")
  expect(key).toContain("Approve key")
  expect(key).not.toContain("dashboard")

  const access = step({ ...active, placement_enabled: false })
  expect(access).toContain("Allow new workspaces")
  expect(access).not.toContain("dashboard")

  expect(step(active)).toContain("dashboard")
})
