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

test("special characters in input names survive form validation and submission", () => {
  for (const name of ["release.version", "it's", "list[0]", 'say "hi"', "100%"]) {
    const key = workflowInputKey(name)
    const schema = buildWorkflowInputFormSchema({
      inputs: { [name]: { type: "string", required: true } },
    })
    const values = schema.parse({ inputs: { [key]: "v" }, arbitrary_json: "" })
    assert.equal(get(values, `inputs.${key}`), "v", name)
    assert.deepEqual(workflowInputValues(values.inputs), { [name]: "v" })
    const missing = schema.safeParse({ inputs: {}, arbitrary_json: "" })
    assert.deepEqual(missing.error?.issues[0]?.path, ["inputs", key])
  }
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
