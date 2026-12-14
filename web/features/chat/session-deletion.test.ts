import assert from "node:assert/strict"
import { test } from "node:test"
import { QueryClient, QueryObserver, queryOptions } from "@tanstack/react-query"
import { deleteChatSession, sessionDeletion, watchedSessionQueries } from "./session-deletion"

test("watch events skip the chat being deleted before the action resolves", async () => {
  const client = new QueryClient()
  const requests: string[] = []
  const reads = ["chatSessionState", "chatInputs", "chatBackground"]
  const observers = ["open", "other"].flatMap((id) =>
    reads.map((read) => {
      const observer = new QueryObserver(client, {
        queryKey: [read, "workspace", "agent", id, "user"],
        initialData: "cached",
        staleTime: Infinity,
        queryFn: async () => {
          requests.push(id)
          return "fresh"
        },
      })
      return observer.subscribe(() => {})
    })
  )
  const watch = () => client.invalidateQueries(watchedSessionQueries(client, "workspace", ...reads))
  try {
    await deleteChatSession(client, "workspace", "agent", "open", async () => {
      assert.equal(sessionDeletion(client, "workspace", "agent", "open"), "deleting")
      await watch()
      assert.deepEqual(requests, ["other", "other", "other"])
      return { success: true }
    })
    assert.equal(sessionDeletion(client, "workspace", "agent", "open"), "deleted")
    await watch()
    assert.equal(requests.includes("open"), false)
  } finally {
    observers.forEach((unsubscribe) => unsubscribe())
    client.clear()
  }
})

test("failed deletes cancel reads before dispatch and restore the chat without discarding data", async () => {
  const client = new QueryClient()
  const scope = ["workspace", "agent", "open"] as const
  const keys = [
    ["chatSessionState", ...scope, "user"],
    ["chatInputs", ...scope],
    ["chatBackground", ...scope],
    ["opencode", "sessionInfo", ...scope],
    ["opencode", "sessionMessages", ...scope],
    ["opencode", "chatHitl", ...scope, "directory"],
    ["opencode", "sessionDiff", ...scope],
  ]
  const aborted: string[][] = []
  const pending = keys.map((queryKey) => {
    client.setQueryData(queryKey, "cached")
    return client.prefetchQuery(
      queryOptions({
        queryKey,
        queryFn: ({ signal }) =>
          new Promise<void>((resolve) => {
            signal.addEventListener("abort", () => {
              aborted.push(queryKey)
              resolve()
            })
          }),
      })
    )
  })
  const failed = await deleteChatSession(client, ...scope, async () => {
    assert.deepEqual(aborted, keys)
    return { success: false }
  })
  await Promise.all(pending)
  assert.equal(failed.success, false)
  assert.equal(sessionDeletion(client, ...scope), null)
  for (const key of keys) {
    assert.equal(client.getQueryData(key), "cached")
    assert.equal(client.getQueryState(key)?.isInvalidated, true)
  }
  await assert.rejects(
    deleteChatSession(client, ...scope, async () => {
      throw new Error("offline")
    }),
    /offline/
  )
  assert.equal(sessionDeletion(client, ...scope), null)
  client.clear()
})
