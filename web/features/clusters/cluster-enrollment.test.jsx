import { expect, mock, test } from "bun:test"
import { AppRouterContext } from "next/dist/shared/lib/app-router-context.shared-runtime"
import { renderToStaticMarkup } from "react-dom/server"
import { TooltipProvider } from "@/components/ui/tooltip"

mock.module("@/features/clusters/actions", () => ({
  disconnectClusterAction: async () => ({}),
  inviteClusterAction: async () => ({}),
}))
const { ClusterEnrollment, invitationStatus } = await import("./cluster-enrollment")

const cluster = (enrollmentId, state = "pending") => ({
  id: "0193f0a0-0000-7000-8000-0000000000aa",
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

const invite = { enrollmentId: "second", invitation: "synthetic-invitation-7c1d" }

test.each([undefined, "first"])(
  "an invitation replacing %p shows only beside its own enrollment",
  (replacedId) => {
    const status = (id) => invitationStatus({ ...invite, replacedId }, id)
    expect(status(replacedId)).toBe("confirming")
    expect(status("second")).toBe("current")
    expect(status("third")).toBe("replaced")
  }
)

test("no invitation is claimed without one from this page", () => {
  expect(invitationStatus({}, undefined)).toBe("none")
  expect(invitationStatus({ error: "Lost", replacedId: "first" }, "first")).toBe("none")
  const html = renderEnrollment(cluster("first"), true)
  expect(html).toContain("Replace invitation")
  expect(html).toContain("The token is no longer shown")
  expect(html).not.toContain("Copy invitation token")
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
  expect(pending).toContain("Cancel invitation")
})

test("a previously joined installation can rejoin with registration off", () => {
  const joined = (state) => renderEnrollment({ ...cluster("first", state), joined: true }, false)
  expect(joined("disconnected")).toContain(">Rejoin<")
  expect(joined("pending")).toContain("Replace invitation")
})

test("the invitation links to the worker guide before and after it is created", () => {
  const guide = "self-hosting-guide/worker.md"
  expect(renderEnrollment(cluster("first"), true)).toContain(guide)
  expect(renderEnrollment(cluster(), true)).toContain(guide)
})
