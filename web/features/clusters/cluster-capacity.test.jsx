import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { TooltipProvider } from "@/components/ui/tooltip"
import { ClusterCapacity } from "./cluster-capacity"

const message = "All 5 agent slots are in use."
const capacity = {
  observed_at: "2026-12-23T06:00:00Z",
  agents: { limit: 5, allocated: 5, awake: 2 },
  steps: {
    running: 3,
    queued: 4,
    cpu: { limit: 4, used: 1.5 },
    memory: { limit: 8 * 1024 ** 3, used: 3 * 1024 ** 3 },
    subagents: { limit: 3, used: 1 },
    scripts: { limit: 0, used: 0 },
  },
  exhausted: [{ code: "agents", message }],
}

function render(connected, report = capacity) {
  return renderToStaticMarkup(
    <TooltipProvider>
      <ClusterCapacity capacity={report} connected={connected} />
    </TooltipProvider>
  )
}

test("capacity is read-only and dated", () => {
  const html = render(true)
  expect(html).toContain(message)
  const text = html.replace(/<[^>]+>/g, " ").replace(/ +/g, " ")
  expect(text).toContain("5 of 5 allocated")
  expect(text).toContain("Awake 2 Other allocated 3 Free 0")
  expect(text).toContain("3 running · 4 queued")
  expect(text).toContain("Scripts 0 Off")
  const values = [...html.matchAll(/aria-valuetext="([^"]+)"/g)].map(([, value]) => value)
  expect(values).toEqual(["1.5 of 4", "3 GiB of 8 GiB", "1 of 3"])
  expect(html).toContain("Updated")
  expect(html).toContain('dateTime="2026-12-23T06:00:00.000Z"')
  expect(html).not.toMatch(/<(input|button|form|select)/)
})

test("an offline cluster shows its last confirmed capacity", () => {
  const html = render(false)
  expect(html).toContain("Last confirmed")
  expect(html).not.toContain("Updated")
  expect(html).toContain("Limits reached at last report")
})

test("lowering limits preserves the reservation and never implies negative free slots", () => {
  const html = render(true, {
    ...capacity,
    agents: { ...capacity.agents, limit: 3 },
    steps: { ...capacity.steps, cpu: { used: 4.5, limit: 4 }, scripts: { used: 2, limit: 0 } },
  })
  const text = html.replace(/<[^>]+>/g, " ").replace(/ +/g, " ")
  expect(text).toContain("5 of 3 allocated")
  expect(text).toContain("Free 0")
  expect(text).toContain("Scripts 2 Off")
  expect(html).toContain('aria-valuetext="4.5 of 4"')
  expect(html).toContain("113%")
  expect(html).not.toContain("Infinity")
})

test("a missing report has no measured values", () => {
  const html = render(true, null)
  expect(html).toContain("Not reported yet")
  expect(html).not.toContain("allocated")
})
