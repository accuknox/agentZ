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

    await page.clock.install()
    const errors = []
    page.on("pageerror", (error) => errors.push(error))
    const requests = []
    let mode = "full"
    await page.route("https://fixture.test/**", async (route) => {
      if (route.request().isNavigationRequest())
        return route.fulfill({
          contentType: "text/html",
          body: '<!doctype html><main style="--font-archivo:sans-serif" class="font-sans"></main>',
        })
      const url = new URL(route.request().url())
      if (!url.pathname.endsWith("/compute")) {
        const pageNumber = url.searchParams.has("page_token") ? 2 : 1
        if (mode === "page-error" && pageNumber === 2)
          return route.fulfill({ status: 503, json: { message: "Page unavailable" } })
        return route.fulfill({
          json: {
            status: "ok",
            rows: [
              {
                cells: [{ text: `Run #${pageNumber}` }, { number: 25 }],
                at: "2026-03-21T17:00:00Z",
              },
            ],
            next_page_token: pageNumber === 1 ? "next" : "",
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
      const [count, step] = {
        "1h": [120, 30],
        "6h": [180, 120],
        "12h": [144, 300],
        "24h": [144, 600],
      }[range]
      const peak = [0, 0.25, 0.75, 1, 1, 0]
      const cpu = { 88: 0.6, 93: 0.5 }
      const points = Array.from({ length: count }, (_, i) => {
        const at = 1774116000 - (count - 1 - i) * step
        if (mode === "asleep") return { at, sleeping: true, disk: 2 ** 30, capacity: 5 * 2 ** 30 }
        if (mode === "empty" || [16, 55, 60, 71, 72].includes(i)) return { at }
        if (i === 18) return { at, memory: 0, restart: true }
        if ([8, 9, 12, 13, 14, 34, 89, 91, 92].includes(i)) return { at, memory: 0 }
        if (i === 41 || i === 56) return { at, sleeping: true, memory: 344 * 2 ** 20 }
        if (i === 47)
          return { at, sleeping: true, cpu: 0.25, disk: mode === "partial" ? undefined : 1024 }
        if ((i > 41 && i < 47) || [57, 59, 82, 90].includes(i)) return { at, sleeping: true }
        if (i === 81) return { at, restart: true, sleeping: true }
        const value = peak[i - 1] ?? (i === 35 ? 0 : (i + 1) / count)
        return {
          at,
          cpu: cpu[i] ?? value,
          memory: value * 2 ** 30,
          memory_limit: 2 ** 30,
          disk: mode === "partial" ? undefined : value * 2 ** 32,
          capacity: 5 * 2 ** 30,
          received: value * 2 ** 20,
          sent: value * 2 ** 19,
          oom: i === 70,
        }
      })
      return route.fulfill({ json: { points, status: mode === "partial" ? "SLEEPING" : "IDLE" } })
    })
    await page.goto("https://fixture.test/agent/compute?keep=1#metrics")
    await page.addStyleTag({ content: css })
    await page.addScriptTag({ content: script })
    const cards = page.locator("section")
    const cpu = cards.first()
    const timeline = page.getByRole("slider", { name: "Inspect resource usage" })
    await timeline.waitFor()
    const layout = () =>
      cards.evaluateAll((nodes) =>
        nodes.map((node) => [node.offsetLeft, node.offsetTop, node.offsetWidth, node.offsetHeight])
      )
    const before = await layout()
    // The curve flattens at the peak and leaves outages and restarts unfilled.
    const area = await cpu.locator('path[fill^="url"]').evaluate((path) => ({
      nearPeak: path.isPointInFill({ x: 3.5, y: 10 }),
      longGap: path.isPointInFill({ x: 13, y: 99 }),
      outage: path.isPointInFill({ x: 16, y: 99 }),
      restart: path.isPointInFill({ x: 18, y: 99 }),
      fallingAsleep: path.isPointInFill({ x: 89, y: 90 }),
      waking: path.isPointInFill({ x: 91, y: 95 }),
    }))
    assert.deepEqual(area, {
      nearPeak: true,
      longGap: false,
      outage: false,
      restart: false,
      fallingAsleep: true,
      waking: true,
    })
    const sleep = await cpu
      .locator('path[class*="fill-muted-foreground"]')
      .evaluate((path) => [41, 42, 46, 47].map((x) => path.isPointInFill({ x, y: 0.5 })))
    assert.deepEqual(sleep, [false, true, true, false])
    const bounds = await timeline.boundingBox()
    const inspect = async (index, y = 40) => {
      await page.mouse.move(bounds.x + (bounds.width * index) / 119, bounds.y + y)
      await page.locator(`[role=slider][aria-valuenow="${index}"]`).waitFor()
    }
    for (const [index, estimate] of [
      [8, 0.075],
      [34, 0.1417],
      [89, 0.2],
      [91, 0.1],
      [92, 0.3],
    ]) {
      await inspect(index)
      assert.ok((await cpu.innerText()).includes(`≈${estimate} cores`))
    }
    assert.match(await cpu.getByRole("tooltip").innerText(), /Estimated/)
    assert.doesNotMatch(await cards.nth(1).innerText(), /Estimated|≈/)
    await inspect(9, bounds.height - 30)
    assert.match(await cards.last().innerText(), /≈42\.67 KiB\/s/)
    for (const index of [13, 16, 55]) {
      await inspect(index)
      assert.match(await cpu.innerText(), /No sample/)
    }
    await inspect(20)
    const time = await timeline.getAttribute("aria-valuetext")
    const readings = await cards.allInnerTexts()
    assert.match(readings[1], /MiB\s*\/ 1 GiB/)
    assert.match(readings[2], /MiB\s*\/ 5 GiB/)
    assert.match(readings[1], /1 GiB\s*512 MiB\s*0/)
    assert.doesNotMatch(readings[0], /cores\s*\//)
    await inspect(35)
    const zeros = await cards.allInnerTexts()
    assert.doesNotMatch(zeros[0], /Estimated|≈/)
    assert.match(zeros[0], /0 cores/)
    assert.match(zeros[1], /0 B\s*\/ 1 GiB/)
    assert.match(zeros[1], /0%/)
    assert.match(zeros[3], /0 B\/s/)
    await inspect(54)
    assert.match(await cpu.innerText(), /Sleep time unknown/)
    assert.doesNotMatch(await cpu.innerText(), /≈/)
    await inspect(61)
    assert.match(await cpu.innerText(), /Wake time unknown/)
    await inspect(41)
    const entering = await cards.allInnerTexts()
    assert.match(entering[0], /0 cores/)
    assert.match(entering[1], /344 MiB/)
    assert.match(entering[3], /0 B\/s/)
    assert.match(entering[4], /0 B\/s/)
    await inspect(43, bounds.height - 30)
    await cards.last().getByText("Sleeping", { exact: true }).waitFor()
    assert.match(await cards.nth(1).innerText(), /0 B/)
    assert.match(await cards.nth(2).innerText(), /—/)
    await inspect(47)
    assert.match(await timeline.getAttribute("aria-valuetext"), /Sleep transition/)
    assert.match(await cpu.innerText(), /0.25 cores/)
    assert.match(await cards.nth(2).innerText(), /1 KiB/)
    await inspect(20, bounds.height - 30)
    assert.deepEqual(await cards.allInnerTexts(), readings)
    if (width >= 512) {
      const tips = page.getByRole("tooltip")
      assert.equal(await tips.count(), 5)
      for (const tip of await tips.allTextContents()) assert.ok(tip.startsWith(time))
    }
    assert.doesNotMatch(readings[0], /%/)
    assert.match(readings[1], /%/)
    await timeline.click({ position: { x: (bounds.width * 20) / 119, y: 40 } })
    await page.mouse.move(5, 5)
    assert.equal(await timeline.getAttribute("aria-valuetext"), time)
    await timeline.press("ArrowRight")
    assert.equal(await timeline.getAttribute("aria-valuenow"), "21")
    await timeline.press("Escape")
    assert.equal(await timeline.getAttribute("aria-valuenow"), "119")
    await inspect(81)
    await cards.nth(1).getByText("Restarted", { exact: true }).waitFor()
    assert.match(await cpu.innerText(), /—/)
    await inspect(82)
    await cpu.getByText("Sleeping", { exact: true }).waitFor()
    await inspect(71)
    await cpu.getByText("After OOM kill", { exact: true }).waitFor()
    await inspect(73)
    assert.equal(await page.getByText("After OOM kill").count(), 0)
    await page.getByRole("button", { name: /OOM killed at/ }).click()
    await cards.nth(1).getByText("OOM killed", { exact: true }).waitFor()
    assert.equal(await timeline.getAttribute("aria-valuenow"), "70")
    await page.getByRole("button", { name: "Return to latest reading" }).click()
    assert.deepEqual(requests, ["1h"])
    const refresh = page.getByRole("button", { name: "Refresh compute metrics" })
    for (const range of ["6h", "12h", "24h", "1h"]) {
      await page.getByRole("button", { name: "Last " + range }).press("Enter")
      await page.getByRole("button", { name: "Last " + range, pressed: true }).waitFor()
      assert.equal(page.url(), `https://fixture.test/agent/compute?keep=1&range=${range}#metrics`)
      await page.locator("[aria-busy=false]").first().waitFor()
      if (range === "1h") assert.deepEqual(requests, ["1h", "6h", "12h", "24h"])
      else assert.equal(requests.at(-1), range)
      const bridged = await cpu
        .locator('path[fill^="url"]')
        .evaluate((area) => area.isPointInFill({ x: 8, y: 99 }))
      assert.equal(bridged, range === "1h")
      assert.deepEqual(await layout(), before)
    }
    await page.goBack()
    await page.getByRole("button", { name: "Last 24h", pressed: true }).waitFor()
    await page.goForward()
    await page.getByRole("button", { name: "Last 1h", pressed: true }).waitFor()
    const setVisibility = (state) =>
      page.evaluate((value) => {
        Object.defineProperty(document, "visibilityState", { configurable: true, value })
        window.dispatchEvent(new Event("visibilitychange"))
      }, state)
    await setVisibility("hidden")
    await page.clock.fastForward(90_000)
    assert.equal(requests.length, 4)
    const resumed = page.waitForResponse("**/compute?range=1h")
    await setVisibility("visible")
    await resumed
    await page.locator("[aria-busy=false]").first().waitFor()
    const polled = page.waitForResponse("**/compute?range=1h")
    await page.clock.fastForward(30_000)
    await polled
    assert.deepEqual(requests.slice(4), ["1h", "1h"])
    mode = "partial"
    await refresh.click()
    await page.getByText("Sleeping").waitFor()
    await page.getByText("No volume statistics", { exact: false }).waitFor()
    await inspect(55)
    await cpu.getByText("No sample", { exact: true }).waitFor()
    mode = "asleep"
    await refresh.click()
    await page.locator('[role=slider][aria-valuetext$="Sleeping"]').waitFor()
    assert.match(await cpu.innerText(), /0 cores/)
    assert.match(await cards.nth(1).innerText(), /0 B/)
    assert.match(await cards.nth(2).innerText(), /1 GiB\s*\/ 5 GiB/)
    mode = "error"
    await refresh.click()
    await page.getByText(/Showing the last readings/).waitFor()
    mode = "empty"
    await page.getByText("Retry").click()
    await page.getByText("No samples for this period").first().waitFor()
    mode = "denied"
    await refresh.click()
    await page.getByText(/no longer have access/).waitFor()
    await page.getByRole("button", { name: "Last 6h" }).click()
    await page.locator("[aria-busy=false]").first().waitFor({ state: "attached" })
    assert.equal(await cards.count(), 0)
    await page.evaluate(() => window.dispatchEvent(new Event("widgets")))
    await page.getByRole("img", { name: "Latency by size scatter plot" }).waitFor()
    await page.getByText("Run #1").waitFor()
    const pie = page.getByRole("region", { name: "Regions" })
    await pie.getByText("75%").waitFor()
    await pie.getByText("25%").waitFor()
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
    assert.deepEqual(errors, [])
    await page.close()
    console.log(
      "Compute, range changes, refresh, gaps and dashboard widgets passed at " + width + "px"
    )
  }
}
