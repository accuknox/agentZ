import assert from "node:assert/strict"
import { test } from "node:test"
import { legacyWorkflowURL } from "./workflow-routes"

const workspace = "/orgs/acme/workspaces/main"

test("old workflow URLs land on the workflow page tabs", () => {
  const cases = [
    ["/workflows/graphs?agent_name=support&workflow_name=triage", "/workflows/support/triage"],
    [
      "/workflows/evaluations?agent_name=support&workflow_name=triage",
      "/workflows/support/triage/evaluations",
    ],
    [
      "/workflows/triggers/runs?agent_name=support&type=schedule&workflow_name=triage&schedule_name=nightly&page_token=abc",
      "/workflows/support/triage/runs?trigger_type=Schedule&schedule_name=nightly",
    ],
    [
      "/workflows/triggers/runs?agent_name=support&type=webhook&workflow_name=triage&webhook_api_key_id=key-1",
      "/workflows/support/triage/runs?trigger_type=Webhook&webhook_api_key_id=key-1",
    ],
    [
      "/workflows/triggers/runs?agent_name=support&type=webhook&workflow_name=triage",
      "/workflows/support/triage/runs?trigger_type=Webhook",
    ],
    [
      "/workflows/triggers/runs/graph?agent_name=support&workflow_name=triage&run_name=triage-x1",
      "/workflows/support/triage/runs/triage-x1",
    ],
    [
      "/workflows/triggers/runs/graph?agent_name=support&workflow_name=triage",
      "/workflows/support/triage/runs",
    ],
  ] as const
  for (const [legacy, current] of cases) {
    assert.equal(legacyWorkflowURL(new URL(workspace + legacy, "http://x")), workspace + current)
  }
})

test("old URLs without a workflow fall back to the nearest list", () => {
  const cases = [
    ["/workflows/graphs", "/workflows"],
    ["/workflows/evaluations?agent_name=support", "/workflows?agent_name=support"],
    ["/workflows/triggers/runs/graph?agent_name=support", "/workflows?agent_name=support"],
    ["/workflows/triggers/runs", "/workflows/triggers"],
    [
      "/workflows/triggers/runs?agent_name=support&type=webhook",
      "/workflows/triggers?agent_name=support&type=webhook",
    ],
  ] as const
  for (const [legacy, current] of cases) {
    assert.equal(legacyWorkflowURL(new URL(workspace + legacy, "http://x")), workspace + current)
  }
})

test("names are path-encoded and current URLs are left alone", () => {
  assert.equal(
    legacyWorkflowURL(
      new URL(`${workspace}/workflows/graphs?agent_name=a%2Fb&workflow_name=c%20d`, "http://x")
    ),
    `${workspace}/workflows/a%2Fb/c%20d`
  )
  for (const path of [
    "/workflows",
    "/workflows/triggers?agent_name=support",
    "/workflows/support/triage/runs",
    "/workflows/graphs/triage",
  ]) {
    assert.equal(legacyWorkflowURL(new URL(workspace + path, "http://x")), undefined)
  }
})
