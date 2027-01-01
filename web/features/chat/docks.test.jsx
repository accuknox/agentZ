import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { PermissionDock } from "./docks"

function render(request) {
  return renderToStaticMarkup(
    <PermissionDock request={request} failed={false} onDecide={() => {}} />
  )
}

test("a destructive change asks about the named item and offers only a one-time decision", () => {
  for (const [action, label] of [
    ["dashboard.update", "Update dashboard"],
    ["dashboard.delete", "Delete dashboard"],
    ["delete_workflow_schedule", "Delete schedule"],
    ["delete_workflows", "Delete workflow"],
  ]) {
    const html = render({ action, resources: ["weekly-report"], save: ["*"] })
    expect(html.match(/weekly-report/g)).toHaveLength(1)
    expect(html).toContain(label)
    expect(html).toContain("Cancel")
    expect(html).not.toContain("Always allow")
  }
})

test("bulk deletion identifies all workflows", () => {
  const html = render({ action: "delete_workflows", resources: ["daily-report", "weekly-report"] })
  expect(html).toContain("daily-report")
  expect(html).toContain("weekly-report")
})

test("connected apps present a supplied question once and respect the allowed choices", () => {
  const request = {
    action: "gateway_create_issue",
    resources: ["acme/web"],
    message: "Create an issue?",
  }
  const html = render({ ...request, save: [] })
  expect(html.match(/Create an issue\?/g)).toHaveLength(1)
  expect(html).toContain("acme/web")
  expect(html).not.toContain("Always allow")
  expect(render({ ...request, save: ["*"] })).toContain("Always allow")
})

test("a browser submission shows its destination and terms for one decision", () => {
  const html = render({
    action: "browser.submit",
    resources: ["tickets.test"],
    metadata: { effect: "Reserve two seats", details: ["Row B", "₹700"] },
    save: [],
  })
  for (const text of ["tickets.test", "Reserve two seats", "Row B", "₹700"]) {
    expect(html.split(text)).toHaveLength(2)
  }
  expect(html).toContain(">Confirm<")
  expect(html).toContain(">Cancel<")
  expect(html).not.toContain("Always allow")
})
