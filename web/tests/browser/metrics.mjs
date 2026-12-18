import assert from "node:assert/strict"

export async function testMetrics(browser, css) {
  const bundle = await Bun.build({
    entrypoints: ["tests/browser/metrics.tsx"],
    format: "iife",
    define: { "process.env": "{}", "process.env.NODE_ENV": '"production"' },
  })
  const script = await bundle.outputs[0].text()
  for (const width of [1280, 390]) {
    const page = await browser.newPage({ viewport: { width, height: 900 } })
    page.setDefaultTimeout(8000)
    await page.clock.install()
    const errors = []
    page.on("pageerror", (error) => errors.push(error))
    const requests = []
    let mode = "full"
    await page.route("https://fixture.test/**", async (route) => {
      const url = new URL(route.request().url())
      if (!url.pathname.endsWith("/compute")) {
        const page = url.searchParams.has("page_token") ? 2 : 1
        if (mode === "page-error" && page === 2)
          return route.fulfill({ status: 503, json: { message: "Page unavailable" } })
        return route.fulfill({
          json: {
            status: "ok",
            rows: [
              { cells: [{ text: `Run #${page}` }, { number: 25 }], at: new Date().toISOString() },
            ],
            next_page_token: page === 1 ? "next" : "",
          },
        })
      }
      const range = url.searchParams.get("range")
      requests.push(range)
      if (mode === "denied") return route.fulfill({ status: 403, json: { code: "forbidden" } })
      if (mode === "error")
        return route.fulfill({
          status: 503,
          json: { code: "metrics_unavailable", message: "Try again" },
        })
      const [count, step] = { "1h": [120, 30], "6h": [180, 120], "24h": [144, 600] }[range]
      const points = Array.from({ length: count }, (_, i) => {
        const at = 1774116000 - (count - 1 - i) * step
        const t = i / count
        if ((i > 40 && i < 47) || mode === "empty") return { at }
        const wave = 0.1 * Math.sin(t * 21) + 0.05 * Math.cos(t * 54) + 0.02 * Math.sin(t * 99)
        const peak = Math.exp(-((t - 0.58) ** 2) / 0.001)
        return {
          at,
          cpu: t * 0.16 + wave + 0.22 + peak * 0.31,
          memory: (0.46 + t * 0.12 + wave * 0.4 + peak * 0.32) * 2 ** 30,
          memory_limit: 2 ** 30,
          disk:
            mode === "partial" ? undefined : (0.4 + t * 0.1 + Math.floor(t * 8) * 0.02) * 2 ** 32,
          capacity: 5 * 2 ** 30,
          received: (0.35 + wave + peak * 0.51) * 2 ** 20,
          sent: (0.17 - wave * 0.7) * 2 ** 20,
          oom: i === Math.floor(count * 0.59),
        }
      })
      return route.fulfill({ json: { points, status: mode === "partial" ? "SLEEPING" : "IDLE" } })
    })
    await page.setContent(
      '<!doctype html><main style="--font-archivo:sans-serif" class="font-sans"></main>'
    )
    await page.addStyleTag({ content: css })
    await page.addScriptTag({ content: script })
    const cards = page.locator("section")
    await page.locator("section .recharts-area-curve").first().waitFor()
    assert.equal(await cards.count(), 4)
    assert.deepEqual(requests, ["1h"])
    const layout = () =>
      cards.evaluateAll((nodes) =>
        nodes.map((node) => {
          const { x, y, width, height } = node.getBoundingClientRect()
          return [x, y, width, height]
        })
      )
    const before = await layout()
    const cpu = page.locator("section[aria-label=CPU] .recharts-surface").first()
    await cpu.hover({ position: { x: 175, y: 80 } })
    await page.waitForFunction(
      () =>
        document.querySelectorAll(".recharts-tooltip-wrapper[style*='visibility: visible']")
          .length === 4
    )
    const dates = await page.locator(".recharts-tooltip-wrapper:visible").allTextContents()
    assert.equal(new Set(dates.map((tip) => tip.slice(0, 16))).size, 1)
    await page.getByRole("button", { name: "1 event" }).click()
    await page.getByRole("dialog").getByText("Out of memory").waitFor()
    await page.keyboard.press("Escape")
    await page.mouse.move(5, 5)
    const refresh = page.getByRole("button", { name: "Refresh compute metrics" })
    for (const range of ["6h", "24h", "1h"]) {
      await page.getByRole("button", { name: "Last " + range }).press("Enter")
      await page.locator("[aria-busy=false]").first().waitFor()
      if (range === "1h") assert.deepEqual(requests, ["1h", "6h", "24h"])
      else assert.equal(requests.at(-1), range)
      assert.deepEqual(await layout(), before)
    }
    const setVisibility = (state) =>
      page.evaluate((value) => {
        Object.defineProperty(document, "visibilityState", { configurable: true, value })
        window.dispatchEvent(new Event("visibilitychange"))
      }, state)
    await setVisibility("hidden")
    await page.clock.fastForward(90_000)
    assert.equal(requests.length, 3)
    const resumed = page.waitForResponse("**/compute?range=1h")
    await setVisibility("visible")
    await resumed
    await page.locator("[aria-busy=false]").first().waitFor()
    const polled = page.waitForResponse("**/compute?range=1h")
    await page.clock.fastForward(30_000)
    await polled
    assert.deepEqual(requests.slice(3), ["1h", "1h"])
    mode = "partial"
    await refresh.click()
    await page.getByText("Sleeping").waitFor()
    await page.getByText("No volume statistics", { exact: false }).waitFor()
    mode = "error"
    await refresh.click()
    await page.getByRole("alert").waitFor()
    mode = "empty"
    await page.getByText("Retry").click()
    await page.getByText("No samples for this period").first().waitFor()
    mode = "denied"
    await refresh.click()
    await page.getByRole("alert").waitFor()
    await page.getByRole("button", { name: "Last 6h" }).click()
    await page.locator("[aria-busy=false]").first().waitFor({ state: "attached" })
    assert.equal(await cards.count(), 0)
    await page.evaluate(() => window.dispatchEvent(new Event("widgets")))
    await page.locator("canvas").waitFor()
    await page.getByText("Run #1").waitFor()
    assert.equal(await cards.count(), 12)
    for (const i of [0, 1, 2, 3, 4, 5, 6, 7, 9, 10])
      await cards.nth(i).locator("svg").first().waitFor({ state: "attached" })
    const table = page.getByRole("region", { name: "Recent runs" })
    const next = table.getByRole("button", { name: "Next" })
    await next.press("Enter")
    await table.getByText("Run #2").waitFor()
    assert.ok(await next.and(page.locator(":focus")).isVisible())
    await table.getByRole("button", { name: /Value/ }).press("Enter")
    await table.getByText("Run #1").waitFor()
    mode = "page-error"
    await next.press("Enter")
    await table.getByText("Page unavailable").waitFor()
    await table.getByRole("button", { name: "Previous" }).press("Enter")
    await table.getByText("Run #1").waitFor()
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
    await page.evaluate(() => document.documentElement.classList.add("dark"))
    assert.deepEqual(errors, [])
    await page.close()
    console.log(
      "Compute, range changes, refresh, gaps and dashboard widgets passed at " + width + "px"
    )
  }
}
