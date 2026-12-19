import { test } from "node:test"
import assert from "node:assert/strict"
import { renderReferences } from "./references.ts"

const date = '- button "Sunday" [ref=e128]'
const venue = '- link "Venue" [ref=e300]'
const tree = [date, venue, "- button [ref=e400]"].join("\n")

test("searches and subsequent pages keep only issued references still in the tree", () => {
  const first = renderReferences(tree, date, 3)
  const search = renderReferences(tree, venue, 4, undefined, first.refs)
  assert.equal(search.text, '- link "Venue" [ref=3-e300]')
  assert.deepEqual([...search.refs.targets.keys()], ["3-e128", "3-e300"])
  const empty = renderReferences(tree, "", 5, undefined, search.refs)
  assert.deepEqual(empty.refs.targets, search.refs.targets)
  const replaced = renderReferences(venue, venue, 6, undefined, empty.refs)
  assert.deepEqual([...replaced.refs.targets.keys()], ["3-e300"])
})

test("full refreshes and intervening navigation invalidate the old references", () => {
  const full = renderReferences(tree, date, 2)
  assert.deepEqual([...full.refs.targets.keys()], ["2-e128"])
  const navigated = renderReferences(tree, venue, 4, undefined, full.refs)
  assert.deepEqual([...navigated.refs.targets.keys()], ["4-e300"])
})
