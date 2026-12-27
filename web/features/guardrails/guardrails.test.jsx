import { expect, mock, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"

mock.module("server-only", () => ({}))
mock.module("next/navigation", () => ({
  useParams: () => ({}),
  usePathname: () => "",
  useRouter: () => ({}),
  useSearchParams: () => new URLSearchParams(),
}))
mock.module("@/features/guardrails/actions", () => ({
  cancelGuardrailCredentialAction: () => {},
  deleteGuardrailConnectionAction: () => {},
  deleteGuardrailPolicyAction: () => {},
  saveGuardrailSettingsAction: () => {},
}))

const { TooltipProvider } = await import("@/components/ui/tooltip")
const { GuardrailSummaries } = await import("./resource-list")
const { GuardrailOrganizationSettings } = await import("./settings")
const { hasSettled, isPending, pendingKeys } = await import("./pending")

const render = (node) => renderToStaticMarkup(<TooltipProvider>{node}</TooltipProvider>)

test("organization settings limit the baseline to hosted workspaces", () => {
  const html = render(
    <GuardrailOrganizationSettings initial={{ mandatoryPolicies: [] }} policies={[]} />
  )
  expect(html).toContain("The organization baseline applies only to hosted workspaces")
})

test("an offline cluster shows dated status without actions", () => {
  const html = render(
    <GuardrailSummaries
      clusterName="Private cluster"
      summaries={[
        { name: "screen", revision: "r", state: "Ready", confirmed_at: "2026-12-23T06:00:00Z" },
      ]}
    />
  )
  expect(html).toContain("Private cluster cannot be reached")
  expect(html).toContain("screen")
  expect(html).toContain('dateTime="2026-12-23T06:00:00.000Z"')
  expect(html).not.toMatch(/<(input|button|form|select)/)
})

test("credentials that need a person are not waited for", () => {
  const status = { state: "Pending", message: "", revision: "" }
  expect(isPending({ status, credential: { state: "queued" } })).toBe(true)
  expect(isPending({ status, credential: { state: "queued", problem: "conflict" } })).toBe(false)
  expect(isPending({ status: { ...status, state: "Ready" } })).toBe(false)
})

test("a rotation is waited for while the provider stays ready", () => {
  const connection = (name, credential) => ({
    name,
    scope: "Organisation",
    status: { state: "Ready" },
    credential,
  })
  for (const state of ["queued", "stored", "canceling", "removing"])
    expect(isPending(connection("a", { state }))).toBe(true)
  expect(isPending(connection("a", { state: "active" }))).toBe(false)

  const waiting = [connection("a", { state: "queued" }), connection("b", { state: "queued" })]
  const shown = pendingKeys(waiting)
  expect(hasSettled(shown, waiting)).toBe(false)
  expect(hasSettled(shown, [connection("a"), waiting[1]])).toBe(true)
  expect(
    hasSettled(shown, [connection("a", { state: "queued", problem: "conflict" }), waiting[1]])
  ).toBe(true)
  expect(hasSettled([], waiting)).toBe(false)
})
