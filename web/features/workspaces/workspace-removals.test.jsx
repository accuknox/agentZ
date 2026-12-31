import { expect, test } from "bun:test"
import { AppRouterContext } from "next/dist/shared/lib/app-router-context.shared-runtime"
import { renderToStaticMarkup } from "react-dom/server"
import { WorkspaceRemovals } from "./workspace-removals"

function render(...rows) {
  return renderToStaticMarkup(
    <AppRouterContext.Provider value={{}}>
      <WorkspaceRemovals rows={rows} />
    </AppRouterContext.Provider>
  )
}

test("workspace deletion shows the current phase or the reason it is blocked", () => {
  const row = { id: "ws", name: "Research", phase: "work" }
  expect(render()).toBe("")
  expect(render(row)).toContain("Stopping active work")
  const offline = render({ ...row, problem: "Waiting for the cluster." })
  expect(offline).toContain("Research")
  expect(offline).toContain("Waiting for the cluster.")
  expect(offline).not.toContain("Stopping active work")
})

test("abandonment keeps an explicit warning and a distinct status in the table", () => {
  const html = render({ id: "ws", name: "Research", phase: "abandoned" })
  expect(html).toContain("<table")
  expect(html).toContain('data-status="failed"')
  expect(html).toContain("Not verified")
  expect(html).toContain("data or work may remain")
})
