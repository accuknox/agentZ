import assert from "node:assert/strict"
import { test } from "node:test"
import type { z } from "zod"
import { inferenceModelInput } from "./schema"

const chat = {
  id: "gpt",
  display_name: "GPT",
  capabilities: { attachment: false, reasoning: false, temperature: true, tool_call: true },
  modalities: { input: ["text"], output: ["text"] },
  limits: { context: 128000, output: 16384 },
} satisfies z.input<typeof inferenceModelInput>

const unbounded = {
  ...chat,
  modalities: { input: ["text"], output: [] },
  limits: { context: 8191 },
} satisfies z.input<typeof inferenceModelInput>

function failedPaths(model: z.input<typeof inferenceModelInput>) {
  const result = inferenceModelInput.safeParse(model)
  return result.success ? [] : result.error.issues.map((issue) => issue.path.join("."))
}

test("non-chat models need no output limit or output types", () => {
  assert.deepEqual(failedPaths({ ...unbounded, endpoints: ["/embeddings"] }), [])
  assert.deepEqual(failedPaths({ ...unbounded, endpoints: ["/rerank", "/embeddings"] }), [])
})

test("chat models, with or without endpoints, need output limits and types", () => {
  assert.deepEqual(failedPaths(chat), [])
  const chatEndpoints: z.input<typeof inferenceModelInput>["endpoints"][] = [
    undefined,
    [],
    ["/embeddings", "/responses"],
  ]
  for (const endpoints of chatEndpoints) {
    assert.deepEqual(failedPaths({ ...unbounded, endpoints }), [
      "modalities.output",
      "limits.output",
    ])
  }
})

test("models list at most nine endpoints", () => {
  assert.deepEqual(failedPaths({ ...unbounded, endpoints: Array(10).fill("/embeddings") }), [
    "endpoints",
  ])
})
