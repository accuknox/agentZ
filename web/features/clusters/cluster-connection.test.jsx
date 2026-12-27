import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { ClusterConnection } from "./cluster-connection"

const notice = "The update to 1.1.0 is waiting for all agents to sleep. Awake now: 2"
const guidance =
  "This worker is too old for workflows. Ask the cluster's administrator to upgrade it."

function render(connection) {
  return renderToStaticMarkup(
    <ClusterConnection
      cluster={{
        id: "1",
        availability: { state: "available" },
        enrollment: { state: "active" },
        connection: {
          state: "connected",
          readiness: { state: "ready", checks: [] },
          features: [
            { name: "Workflows", label: "workflows", state: "incompatible", guidance },
            { name: "Workspaces", label: "workspaces", state: "available" },
          ],
          ...connection,
        },
      }}
    />
  )
}

test("a pending update is explained while the cluster stays ready", () => {
  const html = render({ update_notice: notice })
  expect(html).toContain(notice)
  expect(html).toContain(">Ready</span>")
})

test("only the unsupported feature is listed for a mixed version", () => {
  const html = render({}).replaceAll("&#x27;", "'")
  expect(html).toContain(guidance)
  expect(html).toContain("1 of 2 supported")
  expect(html).not.toContain("Workspaces")
  expect(html).not.toContain(notice)
})

test("an incompatible worker shows common guidance once and marks its retained data", () => {
  const html = render({
    state: "incompatible",
    guidance: "Upgrade this worker.",
    features: ["one", "two"].map((name) => ({
      name,
      label: "Visible " + name,
      state: "incompatible",
      guidance: "Upgrade this worker.",
    })),
  })
  expect(html.match(/Upgrade this worker\./g)).toHaveLength(1)
  expect(html).toContain("Last reported features")
  expect(html).toContain("Last readiness")
})

test("a failed check shows its message without its identifier", () => {
  const html = render({
    readiness: {
      state: "not_ready",
      checks: [{ name: "internal-id", ready: false, message: "Check failed." }],
    },
  })
  expect(html).toContain("Check failed.")
  expect(html).not.toContain("internal-id")
})
