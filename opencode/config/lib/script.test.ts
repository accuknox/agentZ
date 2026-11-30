import assert from "node:assert/strict"
import { test } from "node:test"

import type { AgentTool } from "./gateway/client/types.gen"
import { scriptInput } from "./script"

const tool: AgentTool = {
  name: "lookup",
  description: "Look something up",
  language: "python",
  filename: "lookup.py",
  script: "print(1)",
  inputs: [
    { name: "query", type: "string", description: "What to look up", required: true },
    { name: "limit", type: "integer", description: "Maximum results", required: false },
    { name: "filters", type: "json", description: "Extra filters", required: false },
  ],
}

test("accepts the declared inputs", () => {
  assert.deepEqual(scriptInput(tool).parse({ query: "cats", limit: 3, filters: { a: [1] } }), {
    query: "cats",
    limit: 3,
    filters: { a: [1] },
  })
  assert.deepEqual(scriptInput(tool).parse({ query: "cats" }), { query: "cats" })
})

test("rejects missing, mistyped and undeclared inputs", () => {
  const input = scriptInput(tool)
  assert.equal(input.safeParse({}).success, false)
  assert.equal(input.safeParse({ query: "cats", limit: 1.5 }).success, false)
  assert.equal(input.safeParse({ query: "cats", shell: "rm -rf /" }).success, false)
})

test("describes inputs to the model", () => {
  const schema = scriptInput(tool).toJSONSchema()
  assert.deepEqual(schema.required, ["query"])
  assert.equal(schema.additionalProperties, false)
})
