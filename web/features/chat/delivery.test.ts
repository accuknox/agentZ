import assert from "node:assert/strict"
import { test } from "node:test"
import { createSubmitHandler, followUpDelivery } from "./delivery"
import type { SendMessageInput } from "./use-opencode-send"

test("follow-ups use the preferred delivery only while running, and blocked turns always queue", () => {
  for (const preference of ["queue", "steer"] as const) {
    assert.deepEqual(followUpDelivery(false, true, preference), {
      defaultDelivery: "steer",
      alternateDelivery: "steer",
    })
    assert.deepEqual(followUpDelivery(true, true, preference), {
      defaultDelivery: preference,
      alternateDelivery: preference === "queue" ? "steer" : "queue",
    })
    for (const running of [false, true]) {
      assert.deepEqual(followUpDelivery(running, false, preference), {
        defaultDelivery: "queue",
        alternateDelivery: "queue",
      })
    }
  }
})

const model = {
  chef: "Example",
  chefSlug: "example",
  name: "Chat",
  id: "example:chat",
  providerID: "example",
  modelID: "chat",
}
const message = { text: "hello", files: [], requestID: "request" }

function setup({ blocked = false, live = true, fail = false } = {}) {
  const events: string[] = []
  const sent: SendMessageInput[] = []
  const submit = createSubmitHandler(
    { workspaceId: "workspace", agentName: "agent", coding: true, sessionId: "session" },
    {
      selectedModel: model,
      selectedReasoningVariant: "high",
      sendWaiting: false,
      wakeOnIntent: () => events.push("wake"),
      pushRecent: () => events.push("remember"),
    },
    { live, loading: false, modeMissing: false, mode: "plan", blocked, unavailable: false },
    {
      followSubmission: () => events.push("follow"),
      sendMessage: async (input) => {
        events.push("send")
        if (fail) throw new Error("offline")
        sent.push(input)
      },
      clearRecoveredInput: async () => {
        events.push("clear")
      },
    }
  )
  return { events, sent, submit }
}

test("a pending approval prevents steering but preserves queued model and request identity", async () => {
  const { events, sent, submit } = setup({ blocked: true })
  await assert.rejects(submit(message, "steer"), /not ready/)
  await submit(message, "queue")
  assert.deepEqual(events, ["send", "clear", "remember"])
  assert.deepEqual(sent, [
    {
      ...message,
      delivery: "queue",
      agent: "plan",
      model,
      variant: "high",
      sessionID: "session",
      draft: undefined,
    },
  ])
})

test("a failed steer follows the transcript but retains recovered input for retry", async () => {
  const { events, submit } = setup({ fail: true })
  await assert.rejects(submit(message), /offline/)
  assert.deepEqual(events, ["follow", "send"])
})

test("attachments wake a sleeping agent without sending or clearing the draft", async () => {
  const { events, submit } = setup({ live: false })
  await assert.rejects(
    submit({
      ...message,
      files: [
        {
          type: "file",
          source: "workspace",
          path: "a.txt",
          filename: "a.txt",
          mediaType: "text/plain",
          size: 5,
        },
      ],
    }),
    /not ready for files/
  )
  assert.deepEqual(events, ["wake"])
})
