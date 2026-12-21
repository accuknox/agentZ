import assert from "node:assert/strict"
import { test } from "node:test"
import { createCodeHighlight } from "./code-highlight"

test("streaming keeps finished lines and carries syntax across chunks and corrections", async () => {
  const { highlight, dispose } = await createCodeHighlight("typescript")
  try {
    const first = highlight("/* start\ncontin", true)
    const code = "/* start\ncontinued */\nconst n = 1"
    const next = highlight(code, true)
    assert.equal(first[0], next[0])
    const complete = highlight(code, false)
    const render = (lines: typeof complete) =>
      lines.map((line) => line.map(({ content, htmlStyle }) => ({ content, htmlStyle })))
    assert.deepEqual(render(complete), render(highlight(code, false)))
    highlight(code, true)
    const corrected = "const text = `a\r\nb`\r\n"
    assert.deepEqual(render(highlight(corrected, true)), render(highlight(corrected, false)))
  } finally {
    dispose?.()
  }
})
