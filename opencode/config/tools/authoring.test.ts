import assert from "node:assert/strict"
import { test } from "node:test"
import { Agent, type Plugin } from "@opencode/plugin"
import { AssertInput } from "@opencode/plugin/permission"
import { CallID, type ToolContext } from "@opencode/plugin/promise/tool"

import { zWorkflowScheduleOperation } from "../lib/gateway"
import { client } from "../lib/gateway/client/client.gen"
import { operationID } from "../lib/operation"
import createDashboard from "./create_dashboard"
import createSchedule from "./create_workflow_schedule"
import deleteDashboard from "./delete_dashboard"
import queryDashboard from "./query_dashboard"
import updateDashboard from "./update_dashboard"
import updateSchedule from "./update_workflow_schedule"

const context: ToolContext = {
  sessionID: AssertInput.fields.sessionID.make("ses_authoring"),
  agent: Agent.ID.make("helper"),
  messageID: "msg_response" as ToolContext["messageID"],
  id: CallID.make("call"),
  signal: new AbortController().signal,
  progress: async () => {},
  tool: {
    call: () => {
      throw new Error("Authoring tools do not call other tools")
    },
  },
}

test("each write of a multi-step tool has its own repeatable operation ID", () => {
  const key = operationID(context, "create_prompt")
  assert.equal(zWorkflowScheduleOperation.parse(key), key)
  assert.equal(operationID({ ...context }, "create_prompt"), key)
  assert.notEqual(operationID(context, "create_workflow_schedule"), key)
  assert.notEqual(
    operationID({ ...context, id: "second" as ToolContext["id"] }, "create_prompt"),
    key
  )
})

test("dashboard tools send the reviewed targets, revisions and repeatable keys", async () => {
  const previous = client.getConfig()
  const agent = process.env.AGENTZ_AGENT_NAME
  const sent: Request[] = []
  const approvals: string[] = []
  const permission = {
    assert: async ({ action }) => {
      approvals.push(action)
    },
  } as Plugin.Context["permission"]
  const plugin = { permission } as Plugin.Context
  const revision = crypto.randomUUID()
  const definition = createDashboard.input.parse({
    name: "orders",
    title: "Orders",
    widgets: [
      {
        name: "items",
        title: "Items",
        kind: "table",
        mode: "latest",
        width: "half",
        series: [],
        columns: [{ name: "item", label: "Item", type: "text", sortable: true }],
        thresholds: [],
      },
    ],
  })
  const fakeFetch: typeof fetch = async (input) => {
    assert.ok(input instanceof Request)
    sent.push(input)
    return Response.json({ ...definition, revision })
  }
  try {
    process.env.AGENTZ_AGENT_NAME = "helper"
    client.setConfig({ fetch: fakeFetch })
    await createDashboard.execute(definition, context)
    await createDashboard.execute(definition, context)
    const key = sent[0]?.headers.get("Idempotency-Key")
    assert.ok(key)
    assert.equal(sent[1]?.headers.get("Idempotency-Key"), key)
    await updateDashboard(plugin).execute(
      { ...definition, revision },
      { ...context, id: "edit" as ToolContext["id"] }
    )
    await queryDashboard.execute(
      {
        dashboard_name: "orders",
        charts: {
          revision,
          max_points: 10,
          from: "2026-03-20T00:00:00Z",
          to: "2026-03-21T00:00:00Z",
        },
      },
      context
    )
    await queryDashboard.execute(
      { dashboard_name: "orders", table: { revision, widget_name: "items", page_token: "next" } },
      context
    )
    await deleteDashboard(plugin).execute({ dashboard_name: "orders", revision }, context)
    assert.deepEqual(approvals, ["dashboard.update", "dashboard.delete"])
    const base = "/api/agent/helper/dashboard/orders"
    assert.deepEqual(
      sent.slice(2).map((req) => {
        const url = new URL(req.url)
        assert.equal(url.searchParams.get("revision"), revision)
        return req.method + " " + url.pathname
      }),
      [
        "PUT " + base,
        "POST " + base + "/query",
        "GET " + base + "/widget/items/rows",
        "DELETE " + base,
      ]
    )
    client.setConfig({
      fetch: async () =>
        Response.json(
          { code: "authoring_unresolved", message: "Check saved state before retrying." },
          { status: 503 }
        ),
    })
    await assert.rejects(
      createDashboard.execute(definition, context),
      /Check saved state before retrying/
    )
  } finally {
    client.setConfig(previous)
    if (agent === undefined) delete process.env.AGENTZ_AGENT_NAME
    else process.env.AGENTZ_AGENT_NAME = agent
  }
})

test("schedule updates retain the revision from the local list and report a conflict", async () => {
  const previous = client.getConfig()
  const agent = process.env.AGENTZ_AGENT_NAME
  const revision = '"resource:uid:1:decision"'
  const writes: Request[] = []
  try {
    process.env.AGENTZ_AGENT_NAME = "helper"
    client.setConfig({
      fetch: async (input) => {
        assert.ok(input instanceof Request)
        if (input.method === "GET")
          return Response.json({
            workflow_schedules: [{ name: "daily", workflow_name: "orders", revision }],
          })
        writes.push(input)
        return Response.json(
          { code: "configuration_conflict", message: "Changed" },
          { status: 409 }
        )
      },
    })
    const edit = updateSchedule.input.parse({ name: "daily", schedule: "0 10 * * *" })
    await assert.rejects(updateSchedule.execute(edit, context), /list the schedules again/)
    assert.equal(writes.length, 1)
    assert.equal(writes[0]?.headers.get("If-Match"), revision)
    assert.equal(
      writes[0]?.headers.get("Idempotency-Key"),
      operationID(context, "update_workflow_schedule")
    )
  } finally {
    client.setConfig(previous)
    if (agent === undefined) delete process.env.AGENTZ_AGENT_NAME
    else process.env.AGENTZ_AGENT_NAME = agent
  }
})

for (const replay of [201, 409]) {
  test(`run_now starts one run when its reply is lost and the schedule replays as ${replay}`, async () => {
    const previous = client.getConfig()
    const agent = process.env.AGENTZ_AGENT_NAME
    const runs = new Map<string, string>()
    let created: string | null = null
    let edited = false
    let loseReply = true
    const schedule = () => ({
      name: "daily",
      agent_name: "helper",
      workflow_name: "orders",
      schedule: edited ? "0 7 * * *" : "0 9 * * *",
      time_zone: "UTC",
      suspend: false,
      timeout_seconds: 3600,
      created_at: "2026-03-20T00:00:00Z",
    })
    const conflict = () =>
      Response.json({ code: "conflict", message: "Already exists" }, { status: 409 })
    try {
      process.env.AGENTZ_AGENT_NAME = "helper"
      client.setConfig({
        fetch: async (input) => {
          assert.ok(input instanceof Request)
          const { pathname } = new URL(input.url)
          if (input.method === "GET" && pathname.endsWith("/run")) {
            const items = [...runs.values()].map((name) => ({ name }))
            return Response.json({ workflow_runs: items })
          }
          if (input.method === "GET") return Response.json({ workflow_schedules: [schedule()] })
          if (!pathname.endsWith("/run")) {
            const key = input.headers.get("Idempotency-Key")
            const first = created === null
            created ??= key
            return first || (replay === 201 && key === created && !edited)
              ? Response.json(schedule(), { status: 201 })
              : conflict()
          }
          const key = input.headers.get("Idempotency-Key") ?? crypto.randomUUID()
          runs.set(key, runs.get(key) ?? `daily-${runs.size + 1}`)
          if (loseReply) {
            loseReply = false
            throw new TypeError("connection lost")
          }
          return Response.json({ name: runs.get(key) }, { status: 202 })
        },
      })
      const input = createSchedule.input.parse({
        name: "daily",
        workflow_name: "orders",
        schedule: "0 9 * * *",
        time_zone: "UTC",
        run_now: true,
      })
      await assert.rejects(createSchedule.execute(input, context))
      await createSchedule.execute(input, context)
      assert.deepEqual([...runs.values()], ["daily-1"])
      await createSchedule.execute(input, { ...context, id: "again" as ToolContext["id"] })
      assert.equal(runs.size, 1)
      edited = true
      await assert.rejects(
        createSchedule.execute(input, context),
        /already exists with other settings/
      )
      assert.equal(runs.size, 1)
    } finally {
      client.setConfig(previous)
      if (agent === undefined) delete process.env.AGENTZ_AGENT_NAME
      else process.env.AGENTZ_AGENT_NAME = agent
    }
  })
}
