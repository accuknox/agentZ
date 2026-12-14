import assert from "node:assert/strict"
import { test } from "node:test"
import { get } from "react-hook-form"
import type { WorkflowInputs } from "@/lib/gateway/client"
import {
  buildWorkflowInputFormSchema,
  workflowInputDefaultValues,
  workflowInputKey,
  workflowInputValues,
} from "@/lib/validation/workflow-schedule"

const names = ["release.version", "it's", "list[0]", 'say "hi"', "100%", "plain"]

test("any input name is one form field and round-trips", () => {
  for (const name of names) {
    const key = workflowInputKey(name)
    assert.equal(get({ inputs: { [key]: "v" } }, `inputs.${key}`), "v", name)
    assert.deepEqual(workflowInputValues({ [key]: "v" }), { [name]: "v" })
  }
})

test("a dotted input validates under its own name", () => {
  const contract = {
    inputs: { "release.version": { type: "string", required: true } } satisfies WorkflowInputs,
  }
  const schema = buildWorkflowInputFormSchema(contract)
  const key = workflowInputKey("release.version")
  assert.equal(schema.safeParse({ inputs: { [key]: "v2" }, arbitrary_json: "" }).success, true)
  const missing = schema.safeParse({ inputs: {}, arbitrary_json: "" })
  assert.deepEqual(
    missing.error?.issues.map((issue) => issue.path),
    [["inputs", key]]
  )
})

test("a required checkbox submits false unchecked", () => {
  const inputs = {
    active: { type: "boolean", required: true },
    optional: { type: "boolean", required: false },
    enabled: { type: "boolean", required: true, default: true },
  } satisfies WorkflowInputs
  assert.deepEqual(workflowInputValues(workflowInputDefaultValues(inputs)), {
    active: false,
    optional: undefined,
    enabled: true,
  })
  const schema = buildWorkflowInputFormSchema({ inputs })
  const values = { inputs: workflowInputDefaultValues(inputs), arbitrary_json: "" }
  assert.equal(schema.safeParse(values).success, true)
})
