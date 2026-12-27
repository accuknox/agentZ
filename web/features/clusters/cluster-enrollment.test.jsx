import { beforeEach, expect, mock, test } from "bun:test"
import { AppRouterContext } from "next/dist/shared/lib/app-router-context.shared-runtime"
import { renderToStaticMarkup } from "react-dom/server"
import { TooltipProvider } from "@/components/ui/tooltip"

const clusterId = "0193f0a0-0000-7000-8000-0000000000aa"
const secret = "synthetic-invitation-7c1d"
const requests = []
let refreshes = 0
let respond

const gateway = {
  baseUrl: "http://gateway.test",
  fetch: async (input, init) => {
    requests.push(`${init?.method} ${new URL(String(input)).pathname}`)
    return respond()
  },
}

mock.module("server-only", () => ({}))
mock.module("next/cache", () => ({ refresh: () => refreshes++, revalidatePath: () => {} }))
mock.module("@/data/clusters", () => ({ reserveCluster: () => {} }))
mock.module("@/data/gateway", () => ({ serverCall: () => gateway }))
mock.module("@/data/organizations", () => ({
  organizationActor: async (slug) => (slug === "acme" ? { organizationId: "org" } : undefined),
}))

const { inviteClusterAction } = await import("./actions")
const { ClusterEnrollment, invitationStatus } = await import("./cluster-enrollment")

const cluster = (enrollmentId, state = "pending") => ({
  id: clusterId,
  name: "Oslo",
  joined: false,
  availability: { state: "unavailable" },
  connection: { state: "never_connected" },
  enrollment: enrollmentId && { id: enrollmentId, state, expires_at: "2026-12-24T10:00:00Z" },
})

function renderEnrollment(value, canRegister) {
  return renderToStaticMarkup(
    <AppRouterContext.Provider value={{}}>
      <TooltipProvider>
        <ClusterEnrollment canRegister={canRegister} cluster={value} orgSlug="acme" />
      </TooltipProvider>
    </AppRouterContext.Provider>
  )
}

beforeEach(() => {
  requests.length = 0
  refreshes = 0
  respond = () => Response.json({ cluster: cluster("second"), invitation: secret }, { status: 201 })
})

test("creating an invitation reports the enrollment it belongs to", async () => {
  expect(await inviteClusterAction("acme", clusterId)).toEqual({
    enrollmentId: "second",
    invitation: secret,
  })
  expect(requests).toEqual([`POST /api/cluster/${clusterId}/enrollment`])
  expect(refreshes).toBe(1)
})

test("a failed or refused request returns no invitation", async () => {
  respond = () => Response.json({ code: "conflict", message: "Try again" }, { status: 409 })
  expect(await inviteClusterAction("acme", clusterId)).toEqual({ error: "Try again" })
  expect(refreshes).toBe(1)
  expect((await inviteClusterAction("other", clusterId)).invitation).toBeUndefined()
  expect(requests).toHaveLength(1)
})

for (const [name, replacedId] of [
  ["first", undefined],
  ["replacement", "first"],
]) {
  test(`a ${name} invitation shows only beside its own enrollment`, async () => {
    const invite = { ...(await inviteClusterAction("acme", clusterId)), replacedId }
    expect(invitationStatus(invite, replacedId)).toBe("confirming")
    expect(invitationStatus(invite, "second")).toBe("current")
    expect(invitationStatus(invite, "third")).toBe("replaced")
  })
}

test("an invitation replaced before the page refreshes is never shown", async () => {
  const invite = { ...(await inviteClusterAction("acme", clusterId)), replacedId: "first" }
  expect(["first", "third"].map((id) => invitationStatus(invite, id))).toEqual([
    "confirming",
    "replaced",
  ])
})

test("no invitation is claimed without one from this page", () => {
  expect(invitationStatus({}, undefined)).toBe("none")
  expect(invitationStatus({ error: "Lost", replacedId: "first" }, "first")).toBe("none")
  const html = renderEnrollment(cluster("first"), true)
  expect(html).toContain("Replace invitation")
  expect(html).toContain("Replace it if you no longer have a copy")
  expect(html).not.toContain("Copy invitation")
  expect(html).not.toContain("was replaced")
  expect(html).not.toContain("aria-busy")
})

test("turning off registration blocks invitations for unjoined clusters but keeps cancellation", () => {
  expect(renderEnrollment(cluster(), true)).toContain("Create invitation")
  const reserved = renderEnrollment(cluster(), false)
  expect(reserved).toContain("Registration is off")
  expect(reserved).not.toContain("Create invitation")
  const pending = renderEnrollment(cluster("first"), false)
  expect(pending).not.toContain("Replace invitation")
  expect(pending).not.toContain("Replace it if you no longer have a copy")
  expect(pending).toContain("Cancel invitation")
})

test("a previously joined installation can rejoin with registration off", () => {
  const joined = (state) => renderEnrollment({ ...cluster("first", state), joined: true }, false)
  expect(joined("disconnected")).toContain(">Rejoin<")
  expect(joined("pending")).toContain("Replace invitation")
})
