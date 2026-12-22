import assert from "node:assert/strict"
import { test } from "node:test"
import { QueryClient } from "@tanstack/react-query"
import {
  backgroundActivity,
  sessionActivityOptions,
  sidebarActivity,
  turnActivity,
  turnPresence,
} from "./session-activity"

const waiting = {
  busy: false,
  reconnecting: false,
  approval: false,
  input: false,
  retrying: false,
  subagents: 2,
  steps: true,
  outcome: undefined,
}

test("chat and sidebar agree when work is blocked", () => {
  assert.deepEqual(turnActivity(waiting), {
    activity: "Waiting",
    waitingReason: "Waiting for 2 subagents and steps",
  })
  const input = { ...waiting, input: true, retrying: true }
  assert.equal(turnActivity(input).activity, "Input")
  assert.equal(turnActivity({ ...input, approval: true }).activity, "Approval")
  assert.equal(turnActivity({ ...input, reconnecting: true }).activity, "Reconnecting")
  assert.equal(sidebarActivity("idle", "Waiting", false), "Waiting")
  assert.equal(sidebarActivity("retry", undefined, false), "Retrying")
})

test("only a successful background turn gets an unread result", () => {
  const event = {
    id: "result",
    created: 1,
    durable: { aggregateID: "chat", seq: 1, version: 1 } as const,
    data: { sessionID: "chat" },
  }
  const done = backgroundActivity({ ...event, type: "session.execution.succeeded" })
  assert.equal(sidebarActivity("busy", done, false), "Done")
  assert.equal(sidebarActivity("idle", done, true), null)
  assert.equal(sidebarActivity("idle", undefined, false), null)
  assert.equal(
    backgroundActivity({
      ...event,
      type: "session.execution.interrupted",
      data: { ...event.data, reason: "user" },
    }),
    null
  )
  const failed = backgroundActivity({
    ...event,
    type: "session.execution.failed",
    data: { ...event.data, error: { type: "error", message: "failed" } },
  })
  assert.equal(sidebarActivity("idle", failed, true), "Failed")
})

test("session activity is scoped to the workspace and agent", () => {
  const client = new QueryClient()
  const key = (workspace: string, agent: string) =>
    sessionActivityOptions(workspace, agent, "chat").queryKey
  client.setQueryData(key("one", "billy"), "Approval")
  assert.equal(client.getQueryData(key("one", "billy")), "Approval")
  assert.equal(client.getQueryData(key("two", "billy")), undefined)
  assert.equal(client.getQueryData(key("one", "other")), undefined)
})

test("only requests for the user get an attention gesture, even mid-reply", () => {
  for (const activity of ["Approval", "Input"] as const)
    assert.equal(turnPresence(activity, "responding"), "waiting")
  assert.equal(turnPresence("Waiting", "responding"), "idle")
  assert.equal(turnPresence("Retrying", "thinking"), "idle")
  assert.equal(turnPresence("Reconnecting", "working"), "idle")
  assert.equal(turnPresence("Failed", "working"), "unwell")
  assert.equal(turnPresence(null, "responding"), "idle")
  assert.equal(turnPresence("Working", "thinking"), "thinking")
  assert.equal(turnPresence("Working", "responding"), "working")
})
