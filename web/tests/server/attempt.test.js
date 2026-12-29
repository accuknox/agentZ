import { expect, mock, test } from "bun:test"

mock.module("react", () => ({ useRef: (current) => ({ current }) }))
mock.module("@/features/credentials/authorization-actions", () => ({
  submitAuthorizationClientAction: mock(),
}))

const { useProviderSignIn } = await import("@/features/credentials/use-provider-sign-in")

test("sign-in retries reuse the attempt only for an unchanged draft with an uncertain outcome", async () => {
  const signIn = useProviderSignIn({ organizationId: "org" })
  async function submit(code, provider = "test") {
    let operation
    await signIn({
      draft: { provider },
      start: async (id) => {
        operation = id
        return { error: { code, message: code } }
      },
    })
    return operation
  }
  const first = await submit("network_error")
  expect(first).toBeString()
  expect(await submit("unexpected_response")).toBe(first)
  expect(await submit("cluster_unavailable")).toBe(first)
  const changed = await submit("configuration_unavailable", "other")
  expect(changed).not.toBe(first)
  expect(await submit("denied", "other")).toBe(changed)
  expect(await submit("denied", "other")).not.toBe(changed)
})
