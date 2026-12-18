import assert from "node:assert/strict"
import tailwindcss from "@tailwindcss/postcss"
import { chromium } from "playwright-core"
import postcss from "postcss"

const from = "app/globals.css"
const { css } = await postcss([tailwindcss()]).process(await Bun.file(from).text(), { from })

async function bundle(entry) {
  const result = await Bun.build({
    entrypoints: [`tests/browser/${entry}.tsx`],
    format: "iife",
    define: { "process.env": "{}", "process.env.NODE_ENV": '"production"' },
  })
  return result.outputs[0].text()
}

function layout(locator) {
  return locator.evaluateAll((items) =>
    items.map((item) => {
      const { x, y, width, height } = item.getBoundingClientRect()
      return [x, y, width, height]
    })
  )
}

const [grid, sidebar] = await Promise.all([bundle("grid"), bundle("sidebar")])
const executablePath = process.env.CHROMIUM_PATH || (!process.env.CI && Bun.which("chromium"))
const browser = await chromium.launch({
  executablePath: executablePath || undefined,
  ignoreDefaultArgs: ["--hide-scrollbars"],
})

try {
  for (const width of [390, 1280]) {
    const page = await browser.newPage({ viewport: { width, height: 800 } })
    const errors = []
    page.on("pageerror", (error) => errors.push(error))
    await page.setContent("<!doctype html><main></main>")
    await page.addStyleTag({ content: css })
    await page.addScriptTag({ content: grid })
    const cells = page.locator("tbody td:visible")
    await page.locator("[aria-busy=true] [data-slot=skeleton]").first().waitFor()
    const skeleton = await layout(cells)
    assert.equal(skeleton.length, width === 390 ? 20 : 80)
    await page.evaluate(() => window.dispatchEvent(new Event("load-rows")))
    await page.locator("tbody tr:first-child [data-status=pending]:visible").waitFor()
    assert.deepEqual(await layout(cells), skeleton, `Cell layout shifted at ${width}px`)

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

  for (const state of ["expanded", "collapsed"]) {
    const page = await browser.newPage({ viewport: { width: 1280, height: 540 } })
    await page.setContent(`<!doctype html><html data-sidebar="${state}"><main></main></html>`)
    await page.addStyleTag({ content: css })
    await page.addScriptTag({ content: sidebar })
    const header = page.locator('[data-sidebar="header"]')
    const avatar = header.locator('[data-slot="skeleton"]').first()
    const box = await avatar.boundingBox()
    const radius = await avatar.evaluate((el) => getComputedStyle(el).borderRadius)
    const content = page.locator('[data-sidebar="content"]')
    const placeholders = await layout(content.locator('li [data-slot="skeleton"]:first-child'))
    await page.getByText("Load navigation").click()
    const scrollbar = () => content.evaluate((el) => getComputedStyle(el).scrollbarWidth)
    assert.equal(await scrollbar(), "none")
    const loaded = header.locator('[data-slot="avatar"]')
    assert.deepEqual(await loaded.boundingBox(), box)
    assert.equal(await loaded.evaluate((el) => getComputedStyle(el).borderRadius), radius)
    assert.deepEqual(await layout(content.locator("li svg")), placeholders)
    if (state === "expanded") {
      const scrollTop = await content.evaluate((el) => {
        el.scrollTop = 40
        return el.scrollTop
      })
      assert.equal(scrollTop, 40)
    }
    await page.getByText("Show scrollbar").click()
    assert.notEqual(await scrollbar(), "none")
    await page.getByText("Hide scrollbar").click()
    assert.equal(await scrollbar(), "none")
    console.log(`Sidebar geometry and scrollbar preference passed when ${state}`)
    await page.close()
  }
} finally {
  await browser.close()
}
