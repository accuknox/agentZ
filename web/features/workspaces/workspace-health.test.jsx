import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { TooltipProvider } from "@/components/ui/tooltip"
import { HealthNotice, LimitsNotice } from "./workspace-health"

const confirmed = "2026-12-23T06:00:00Z"
const healthy = {
  placement: "Berlin",
  availability: { state: "available" },
  confirmed_at: confirmed,
  unavailable_features: [],
  capacity_confirmed_at: confirmed,
  exhausted: [],
}

function render(notice) {
  return renderToStaticMarkup(<TooltipProvider>{notice}</TooltipProvider>)
}

test("a healthy cluster shows nothing", () => {
  expect(render(<HealthNotice health={healthy} />)).toBe("")
  expect(render(<LimitsNotice health={healthy} />)).toBe("")
})

test("an offline cluster shows its cause and last confirmation", () => {
  const availability = {
    state: "unavailable",
    code: "offline",
    message: "This cluster is offline.",
  }
  const html = render(<HealthNotice health={{ ...healthy, availability }} />)
  expect(html).toContain("Berlin is unavailable")
  expect(html).toContain("This cluster is offline. Work already running there can continue.")
  expect(html).toContain('dateTime="2026-12-23T06:00:00.000Z"')
})

test("an abandoned cluster warns about what may remain and promises nothing", () => {
  const message = "This cluster was abandoned. Data and work may remain on it."
  const availability = { state: "unavailable", code: "removed", message }
  const html = render(<HealthNotice health={{ ...healthy, availability }} />)
  expect(html).toContain("Berlin is unavailable")
  expect(html).toContain(message)
  expect(html).toContain("Last confirmed")
  expect(html).not.toMatch(/reconnect|can continue/)
})

test("an unsupported feature leaves the cluster usable and hides its identifier", () => {
  const unavailable_features = [
    { name: "AgentFiles", label: "agent files", state: "incompatible", guidance: "Upgrade it." },
    { name: "FutureService", label: "this feature", state: "incompatible" },
  ]
  const html = render(<HealthNotice health={{ ...healthy, unavailable_features }} />)
  expect(html).toContain("Upgrade it.")
  expect(html).toContain("Everything else keeps working.")
  expect(html).not.toMatch(/AgentFiles|FutureService/)
})

test("a full cluster is a limit, not a failure", () => {
  const message = "All 5 agent slots are in use."
  const health = {
    ...healthy,
    availability: { state: "full", code: "agents", message },
    exhausted: [{ code: "agents", message }],
  }
  expect(render(<HealthNotice health={health} />)).toBe("")
  expect(render(<LimitsNotice health={health} />)).toContain(message)
})
