import { test } from "node:test"
import assert from "node:assert/strict"
import { prune, renderChanges, renderReferences, type References } from "./references.ts"

const venue = '- link "Venue" [ref=e300]'
const empty = (version: number): References => ({ version, targets: new Map() })

test("references survive partial reads until their element leaves the page", () => {
  const refs = empty(3)
  renderReferences('- button "Sunday" [ref=e128]', refs, { e128: {} })
  assert.equal(renderReferences(venue, refs, { e300: {} }), '- link "Venue" [ref=3-e300]')
  assert.deepEqual([...refs.targets.keys()], ["3-e128", "3-e300"])
  prune(refs, { e300: {} })
  assert.deepEqual([...refs.targets.keys()], ["3-e300"])
})

test("changes drop removed references and issue added ones", () => {
  const refs = empty(2)
  renderReferences('- button "Book" [ref=e1]', refs, { e1: {} })
  const text = renderChanges(
    {
      kind: "delta",
      baseRevision: 1,
      revision: 2,
      changes: [
        { op: "remove", ref: "@e1" },
        { op: "add", ref: "@e9" },
      ],
      treeChange: { startLine: 4, deleteCount: 1, lines: ['- button "Booked" [ref=e9]'] },
    },
    refs
  )
  assert.match(text, /ref=2-e9/)
  assert.deepEqual([...refs.targets.keys()], ["2-e9"])
})
