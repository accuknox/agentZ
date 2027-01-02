import { testForms } from "./forms.mjs"
import { testMetrics } from "./metrics.mjs"
import assert from "node:assert/strict"
import tailwindcss from "@tailwindcss/postcss"
import { chromium } from "playwright-core"
import postcss from "postcss"

const from = "app/globals.css"
const { css } = await postcss([tailwindcss()]).process(await Bun.file(from).text(), { from })
const bundle = await Bun.build({
  entrypoints: ["tests/browser/grid.tsx"],
  format: "iife",
  define: { "process.env": "{}", "process.env.NODE_ENV": '"production"' },
})
const script = await bundle.outputs[0].text()
const executablePath = process.env.CHROMIUM_PATH || (!process.env.CI && Bun.which("chromium"))
const browser = await chromium.launch({ executablePath: executablePath || undefined })

try {
  await testForms(browser, css)
  await testMetrics(browser, css)
  for (const width of [390, 1280]) {
    const page = await browser.newPage({ viewport: { width, height: 800 } })
    const errors = []
    page.on("pageerror", (error) => errors.push(error))
    await page.setContent("<!doctype html><main></main>")
    await page.addStyleTag({ content: css })
    await page.addScriptTag({ content: script })
    const cells = page.locator("tbody td:visible")
    const layout = () =>
      cells.evaluateAll((items) =>
        items.map((cell) => {
          const { x, y, width, height } = cell.getBoundingClientRect()
          return [x, y, width, height]
        })
      )
    await page.locator("[aria-busy=true] [data-slot=skeleton]").first().waitFor()
    const skeleton = await layout()
    assert.equal(skeleton.length, width === 390 ? 20 : 80)
    await page.evaluate(() => window.dispatchEvent(new Event("load-rows")))
    await page.locator("tbody tr:first-child [data-status=pending]:visible").waitFor()
    assert.deepEqual(await layout(), skeleton, `Cell layout shifted at ${width}px`)

    const trigger = page.getByRole("button", { name: "Open secret menu" }).first()
    await trigger.press("ArrowDown")
    const focused = page.locator("[role=menuitem]:focus")
    await focused.waitFor()
    await page.evaluate(() => window.dispatchEvent(new Event("refresh-rows")))
    await page.locator("tbody tr:first-child [data-status=succeeded]:visible").waitFor()
    assert.ok(await focused.isVisible(), "Row menu lost focus on refresh")
    await page.keyboard.press("Escape")
    await trigger.and(page.locator(":focus")).waitFor()

    await page.getByRole("button", { name: "Open secret menu" }).nth(1).press("ArrowDown")
    await page.getByRole("menuitem", { name: "Delete" }).press("Enter")
    const dialog = page.getByRole("dialog")
    await dialog.getByRole("heading", { name: "Delete SECOND_KEY?" }).waitFor()
    await page.evaluate(() => window.dispatchEvent(new Event("insert-row")))
    await page.locator("tbody tr:first-child", { hasText: "ADDED_KEY" }).waitFor()
    assert.equal(await dialog.getByRole("heading").textContent(), "Delete SECOND_KEY?")
    assert.equal(await dialog.locator("input[name=key]").inputValue(), "SECOND_KEY")
    await page.keyboard.press("Escape")
    await dialog.waitFor({ state: "detached" })

    await page.evaluate(() => window.dispatchEvent(new Event("revoke-delete")))
    await trigger.waitFor({ state: "detached" })
    assert.deepEqual(errors, [])
    console.log(`Grid layout, menu focus, and delete target passed at ${width}px`)
    await page.close()
  }
} finally {
  await browser.close()
}
