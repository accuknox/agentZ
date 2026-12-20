import { test } from "node:test"
import assert from "node:assert/strict"
import { renderReferences } from "./references.ts"

const date = '- button "Sunday" [ref=e128]'
const venue = '- link "Venue" [ref=e300]'
const ids = { e128: {}, e300: {}, e400: {} }

test("searches and subsequent pages keep only issued references still in the tree", () => {
  const first = renderReferences(date, 3, ids)
  const search = renderReferences(venue, 4, ids, first.refs)
  assert.equal(search.text, '- link "Venue" [ref=3-e300]')
  assert.deepEqual([...search.refs.targets.keys()], ["3-e128", "3-e300"])
  const empty = renderReferences("", 5, ids, search.refs)
  assert.deepEqual(empty.refs.targets, search.refs.targets)
  const replaced = renderReferences(venue, 6, { e300: {} }, empty.refs)
  assert.deepEqual([...replaced.refs.targets.keys()], ["3-e300"])
})

test("agent-browser attributes preserve links and checkbox state", () => {
  const text =
    '- link "Docs" [ref=e1, url=https://example.com/?ref=e2]\n- checkbox [checked=false, ref=e2]'
  const rendered = renderReferences(text, 7, { e1: {}, e2: {} })
  assert.equal(
    rendered.text,
    '- link "Docs" [ref=7-e1, url=https://example.com/?ref=e2]\n- checkbox [checked=false, ref=7-e2]'
  )
})
