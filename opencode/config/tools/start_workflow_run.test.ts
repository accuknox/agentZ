import assert from "node:assert/strict"
import { test } from "node:test"
import { Agent, type Plugin } from "@opencode/plugin"
import { AssertInput } from "@opencode/plugin/permission"
import { CallID, type ToolContext } from "@opencode/plugin/promise/tool"

import { client } from "../lib/gateway/client/client.gen"
import type { Inputs } from "../lib/input"
import startWorkflowRun from "./start_workflow_run"

const context: ToolContext = {
  sessionID: AssertInput.fields.sessionID.make("ses_chat"),
  agent: Agent.ID.make("helper"),
  messageID: "msg_response" as ToolContext["messageID"],
  id: CallID.make("call"),
  signal: new AbortController().signal,
  progress: async () => {},
  tool: {
    call: () => {
      throw new Error("Starting a run calls no other tool")
    },
  },
}

test("a continued run names the failed one and sends no inputs", async () => {
  const sent: unknown[] = []
  const previous = client.getConfig()
  const agent = process.env.AGENTZ_AGENT_NAME
  process.env.AGENTZ_AGENT_NAME = "helper"
  client.setConfig({
    fetch: Object.assign(
      async (input: RequestInfo | URL) => {
        assert.ok(input instanceof Request)
        sent.push(await input.json())
        return Response.json(
          {
            name: "report-2",
            workflow_name: "report",
            trigger_type: "Manual",
            stage_counts: {},
            timeout_seconds: 3600,
            status: "Pending",
            reason: "Pending",
            message: "",
            created_at: "2027-01-01T00:00:00Z",
          },
          { status: 202 }
        )
      },
      { preconnect: () => {} }
    ),
  })
  type Session = Plugin.Context["session"]
  type SessionInfo = Awaited<ReturnType<Session["get"]>>
  const chat: Partial<SessionInfo> = { id: context.sessionID }
  const session: Partial<Session> = { get: async () => chat as SessionInfo }
  const inputs: Inputs = { input: async () => undefined, stop: () => {} }
  const tool = startWorkflowRun({ session: session as Session } as Plugin.Context, inputs)
  const start = (input: object) => tool.execute(tool.input.parse(input), context)
  try {
    await start({ workflow_name: "report", continue_run: "report-1" })
    await start({ workflow_name: "report" })
    await assert.rejects(
      start({ workflow_name: "report", continue_run: "report-1", inputs: { a: 1 } }),
      /Omit the inputs/
    )
  } finally {
    client.setConfig(previous)
    if (agent === undefined) delete process.env.AGENTZ_AGENT_NAME
    else process.env.AGENTZ_AGENT_NAME = agent
  }
  const common = { delivery: { session_id: "ses_chat" }, timeout_seconds: 3600 }
  assert.deepEqual(sent, [
    { ...common, continue_run: "report-1" },
    { ...common, inputs: {} },
  ])
})
