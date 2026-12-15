import assert from "node:assert/strict"
import { test } from "node:test"
import { resourceKey, resourceOptions } from "./resource-reference"

test("same-named choices retain their scope and only submit the resource reference", () => {
  const local = { scope: "Workspace", name: "shared" } as const
  const inherited = { scope: "Organisation", name: "shared" } as const
  const page = [inherited, { ...local, can_modify: true }]
  const choices = resourceOptions([...page, inherited])
  assert.deepEqual([...choices.values()], [inherited, local])
  assert.deepEqual(choices.get(resourceKey(local)), local)
  assert.deepEqual(choices.get(resourceKey(inherited)), inherited)
})
