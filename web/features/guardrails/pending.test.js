import { expect, test } from "bun:test"
import { hasSettled, isPending, pendingKeys } from "./pending"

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
