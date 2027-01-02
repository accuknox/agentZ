import { test } from "node:test"
import assert from "node:assert/strict"
import { Identity, type Snapshot } from "./identity.ts"

type Tab = { session: string; url: string }

function profile() {
  const state: Snapshot = { cookies: new Map(), storage: new Map() }
  const identity = new Identity<Tab>(
    async () => structuredClone(state),
    (tab) => tab.url
  )
  const signIn = (domain: string, value: string) =>
    state.cookies.set(JSON.stringify([domain, "/", "session"]), value)
  return { identity, state, signIn }
}

test("another conversation's pages on the website must look again after a sign-in changes", async () => {
  const { identity, signIn } = profile()
  const a = { session: "a", url: "https://shop.test/account" }
  const b = { session: "b", url: "https://www.shop.test/cart" }
  const unrelated = { session: "b", url: "https://news.test/" }
  const tabs = [a, b, unrelated]
  await identity.enter("b", [], tabs)
  await identity.enter("a", [], tabs)
  signIn(".shop.test", "someone-else")
  assert.deepEqual(await identity.enter("a", [], tabs), [])
  assert.deepEqual(await identity.enter("b", [], tabs), [b])
  assert.deepEqual(await identity.enter("b", [], tabs), [])
})

test("a person signing in privately is noticed before the next action elsewhere", async () => {
  const { identity, signIn } = profile()
  const a = { session: "a", url: "https://shop.test/" }
  const b = { session: "b", url: "https://shop.test/" }
  await identity.enter("a", [], [a, b])
  await identity.enter("b", ["a"], [a, b])
  signIn("shop.test", "new")
  assert.deepEqual(await identity.enter("b", ["a"], [a, b]), [b])
})

test("sign-ins kept in local storage count only for the same origin", async () => {
  const { identity, state } = profile()
  const a = { session: "a", url: "https://app.test/" }
  const b = { session: "b", url: "https://app.test/inbox" }
  const other = { session: "b", url: "https://api.app.test/" }
  state.storage.set("https://app.test", new Map([["auth", "one"]]))
  state.storage.set("https://api.app.test", new Map())
  await identity.enter("a", [], [a, b, other])
  state.storage.set("https://app.test", new Map([["auth", "two"]]))
  assert.deepEqual(await identity.enter("b", [], [a, b, other]), [b])
})

test("a change during overlapping work marks every affected page", async () => {
  const { identity, signIn } = profile()
  const a = { session: "a", url: "https://shop.test/" }
  const b = { session: "b", url: "https://shop.test/" }
  const c = { session: "c", url: "https://shop.test/" }
  await identity.enter("c", [], [a, b, c])
  await identity.enter("a", ["b"], [a, b, c])
  signIn("shop.test", "new")
  assert.deepEqual(await identity.enter("c", [], [a, b, c]), [a, b, c])
})
