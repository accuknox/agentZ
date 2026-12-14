import assert from "node:assert/strict"
import { test } from "node:test"
import type { SessionRequestMessage } from "@opencode/plugin/promise/session"

import { admittedInput } from "./input"

const first = "0b7e3b0e-8f0a-4c55-9d1e-2f6f5a1c0a01"
const second = "6c1d2a44-3b5e-4f7a-8a9b-0c1d2e3f4a5b"

function message(
  role: "user" | "assistant",
  metadata?: Record<string, unknown>
): SessionRequestMessage {
  return { role, content: [{ type: "text", text: "..." }], metadata }
}

test("the newest admitted input in the window started the step", () => {
  const messages = [
    message("user", { "agentz.dev/input-id": first }),
    message("assistant"),
    message("user", { "agentz.dev/input-id": second }),
    message("user"),
  ]
  assert.equal(admittedInput(messages), second)
})

test("messages without a gateway input id never bind a step", () => {
  const messages = [
    message("user", { "agentz.dev/input-id": first }),
    message("user", { "agentz.dev/input-id": "not-a-uuid" }),
    message("user", { "agentz.dev/input-id": 42 }),
  ]
  assert.equal(admittedInput(messages), first)
  assert.equal(admittedInput([message("user"), message("assistant")]), undefined)
})
