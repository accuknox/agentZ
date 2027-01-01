import { test } from "node:test"
import assert from "node:assert/strict"
import { findText, prune, renderChanges, renderReferences, type References } from "./references.ts"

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

test("agent-browser attributes preserve links and checkbox state", () => {
  const text =
    '- link "Docs" [ref=e1, url=https://example.com/?ref=e2]\n- checkbox [checked=false, ref=e2]'
  assert.equal(
    renderReferences(text, empty(7), { e1: {}, e2: {} }),
    '- link "Docs" [ref=7-e1, url=https://example.com/?ref=e2]\n- checkbox [checked=false, ref=7-e2]'
  )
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
  assert.equal(
    text,
    'Page changed at line 5. Replaced 1 lines with 1.\n- button "Booked" [ref=2-e9]'
  )
  assert.deepEqual([...refs.targets.keys()], ["2-e9"])
})

const shows = [
  '- heading "Tickets"',
  "- navigation",
  '  - link "Home"',
  '  - link "Offers"',
  '  - link "Help"',
  '  - link "Gift cards"',
  "- list",
  "  - listitem",
  '    - heading "PVR ICON"',
  "    - paragraph",
  '      - StaticText "Screen 4"',
  '    - button "7:30 PM"',
  '    - StaticText "Rs 480"',
]

test("a text match keeps the lines that explain it", () => {
  assert.deepEqual(findText(shows.join("\n"), "rs 480").split("\n"), shows.slice(6))
})

test("separate matches are marked and a missing one is empty", () => {
  const found = findText(shows.join("\n"), "tickets")
  assert.deepEqual(found.split("\n"), shows.slice(0, 5))
  const both = ['- text "a"', ...Array(20).fill("- separator"), '- text "a"'].join("\n")
  assert.equal(
    findText(both, 'a"')
      .split("\n")
      .filter((line) => line === "…").length,
    1
  )
  assert.equal(findText(both, "absent"), "")
})

test("many matches stay compact", () => {
  const rows = Array.from({ length: 50 }, (_, i) => `- row\n  - text "Price ${i}"\n  - image`)
  const found = findText(rows.join("\n"), "price").split("\n")
  assert.equal(found.filter((line) => line.includes("image")).length, 0)
  assert.equal(found.filter((line) => line.includes("row")).length, 50)
})
