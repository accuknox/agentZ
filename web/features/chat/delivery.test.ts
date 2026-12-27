import assert from "node:assert/strict"
import { test } from "node:test"
import {
  createReadyGate,
  createSubmitHandler,
  followUpDelivery,
  remoteChatNotice,
} from "./delivery"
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
const message = { text: "Use $review", skills: ["review"], files: [], requestID: "request" }

function setup({ blocked = false, live = true, fail = false, newChat = false } = {}) {
  const events: string[] = []
  const sent: SendMessageInput[] = []
  const submit = createSubmitHandler(
    {
      workspaceId: "workspace",
      agentName: "agent",
      coding: true,
      sessionId: newChat ? undefined : "session",
    },
    {
      selectedModel: newChat ? undefined : model,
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

test("a new chat sends while its agent wakes and picks the model once awake", async () => {
  const { events, sent, submit } = setup({ live: false, newChat: true })
  await submit(message)
  assert.deepEqual(events, ["wake", "follow", "send", "clear"])
  assert.equal(sent[0]?.model, undefined)
  assert.equal(sent[0]?.sessionID, undefined)
})

test("an awake agent still needs a model to send", async () => {
  const { events, submit } = setup({ newChat: true })
  await assert.rejects(submit(message), /not ready/)
  assert.deepEqual(events, [])
})

test("the ready gate holds sends until the agent is ready", async () => {
  const gate = createReadyGate()
  let ready: unknown
  void gate.wait().then((value) => (ready = value))
  gate.settle(undefined)
  await Promise.resolve()
  assert.equal(ready, undefined)
  gate.settle({ model, variant: "high" })
  await Promise.resolve()
  assert.deepEqual(ready, { model, variant: "high" })
  assert.deepEqual(await gate.wait(), { model, variant: "high" })
})

test("a failed wake rejects only the sends already waiting", async () => {
  const gate = createReadyGate()
  const waiting = gate.wait()
  gate.fail(new Error("agent did not wake up"))
  await assert.rejects(waiting, /did not wake up/)
  const next = gate.wait()
  gate.settle({ model })
  assert.deepEqual(await next, { model })
})

test("disconnect distinguishes uncertain work, saved Stop and verified settlement", () => {
  const remote = { connected: false, active: true, last_updated: "2026-02-25T01:02:03Z" }
  assert.match(remoteChatNotice(remote, false, true) ?? "", /Last conversation update/)
  assert.doesNotMatch(remoteChatNotice(remote, false, true) ?? "", /saved/)
  assert.match(remoteChatNotice(remote, true, true) ?? "", /Work may continue/)
  // An abandoned cluster is offline too, and it never returns.
  assert.doesNotMatch(remoteChatNotice(remote, true, true) ?? "", /reconnect/)
  const outdated = remoteChatNotice(remote, false, true, "This cluster is too old for chats.") ?? ""
  assert.match(outdated, /^This cluster is too old for chats\. Your draft stays here\./)
  assert.doesNotMatch(outdated, /disconnected/)
  const connected = { ...remote, connected: true }
  assert.match(remoteChatNotice(connected, true, false) ?? "", /Stopping/)
  const stopped = { ...connected, stopped_at: remote.last_updated }
  assert.equal(remoteChatNotice(stopped, false, false), undefined)
  assert.match(
    remoteChatNotice({ ...stopped, active: false }, false, false) ?? "",
    /External actions/
  )
})
