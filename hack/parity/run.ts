import assert from "node:assert/strict"
import { sealCredential } from "../../web/features/credentials/seal"
import { createSseClient } from "../../web/lib/gateway/client/core/serverSentEvents.gen"
import type {
  Agent,
  Sandbox,
  SandboxInference,
  ChatSession,
  DashboardTimePoint,
  EventTrailEvent,
  RunStep,
  SecretListItem,
  WorkflowRunSummary,
  WorkflowSchedule,
} from "../../web/lib/gateway/client"
import { operations } from "./inventory.mjs"

const uuid = () => crypto.randomUUID()
function env(name: string) {
  const value = process.env[name]
  assert(value, "Missing " + name)
  return value
}

const scenarios = [
  "sandbox",
  "agent",
  "credential",
  "dashboard",
  "tools",
  "workflow",
  "chat",
  "steps",
  "stop",
  "history",
]
const [placement = "both", selection = "all"] = process.argv.slice(2)
assert(["hosted", "byoc", "both"].includes(placement))
assert(selection === "all" || scenarios.includes(selection))
const targets = placement === "both" ? ["hosted", "byoc"] : [placement]
const prefix = "parity-" + uuid().slice(0, 12)
const seen = new Map<string, Set<string>>()

async function until<T>(label: string, check: () => Promise<T>, seconds = 90) {
  const deadline = Date.now() + seconds * 1000
  do {
    const result = await check()
    if (result) return result
    await Bun.sleep(2000)
  } while (Date.now() < deadline)
  throw Error("Timed out waiting for " + label)
}

type Message = {
  type: string
  text?: string
  finish?: string
  error?: unknown
  content?: { type: string; text?: string }[]
}
type Test = (name: string, fn: () => Promise<unknown>) => Promise<boolean>
type Cleanup = Map<string, () => Promise<unknown>>
type Options = {
  body?: unknown
  query?: Record<string, string>
  path?: Record<string, string>
  key?: string
  revision?: string
  expect?: number[]
}

async function workspace(target: string) {
  const id = env(target.toUpperCase() + "_WORKSPACE")
  const mintURL = new URL("/api/gateway/token", env("WEB_URL"))
  mintURL.search = new URLSearchParams({
    workspace_id: id,
    organization_id: env("ORG_ID"),
  }).toString()
  const cookie = env("COOKIE_JAR")
  const origin = env("GATEWAY_URL")
  let refresh = 0
  let token = ""
  let user = ""
  const agentName = prefix + "-" + target
  const marker = "synthetic-" + agentName + "-" + uuid()
  const sandboxName = agentName
  const covered = new Set<string>()
  seen.set(target, covered)
  async function api(op: string, options: Options = {}) {
    if (Date.now() >= refresh) {
      const mint = await Bun.$`curl -fsS --max-time 15 -b ${cookie} ${mintURL.href}`
        .quiet()
        .nothrow()
      assert.equal(mint.exitCode, 0, "Workspace token request failed")
      token = mint.json().token
      const payload = token.split(".")[1]
      assert(payload, "Workspace token is not a JWT")
      const claims = JSON.parse(Buffer.from(payload, "base64url").toString())
      assert(claims.user_id && (!user || claims.user_id === user), "Workspace user changed")
      assert(
        claims.scope_id === id &&
          claims.organization_id === env("ORG_ID") &&
          claims.scope_type === "workspace"
      )
      refresh = claims.exp * 1000 - 15000
      user = claims.user_id
    }
    const route = operations.get(op)
    assert(route, "Missing API operation " + op)
    const params: Record<string, string> = {
      agentName,
      sandboxName,
      workspaceId: id,
      ...options.path,
    }
    const path = route.path.replace(/\{(\w+)\}/g, (_: string, name: string) => {
      assert(params[name], "Missing " + name + " for " + op)
      return encodeURIComponent(params[name])
    })
    const url = new URL(path, origin)
    if (options.query) url.search = new URLSearchParams(options.query).toString()
    const body = JSON.stringify(options.body)
    if (target === "byoc") assert(!body?.includes(marker), "Plaintext in customer request")
    const requestId = uuid()
    const init = {
      method: route.method,
      redirect: "error" as const,
      signal: AbortSignal.timeout(45000),
      headers: {
        Authorization: "Bearer " + token,
        "X-Request-ID": requestId,
        "X-AgentZ-Workspace-ID": id,
        ...(body && { "Content-Type": "application/json" }),
        ...(options.key && { "Idempotency-Key": options.key }),
        ...(options.revision && { "If-Match": options.revision }),
      },
    }
    if (op === "watchAgents") {
      const controller = new AbortController()
      const signal = AbortSignal.any([controller.signal, init.signal])
      const { stream } = createSseClient({
        url: url.href,
        ...init,
        signal,
        serializedBody: body,
        sseMaxRetryAttempts: 1,
      })
      try {
        for await (const snapshot of stream) {
          assert(!JSON.stringify(snapshot).includes(marker), "Credential marker in watch")
          covered.add(op)
          return snapshot
        }
        throw Error("No agent watch snapshot")
      } finally {
        controller.abort()
      }
    }
    const response = await fetch(url, { ...init, body })
    const raw = await response.text()
    assert(!raw.includes(marker), "Credential marker in " + op + " response")
    const json =
      raw && response.headers.get("content-type")?.includes("json") ? JSON.parse(raw) : null
    if (
      options.expect
        ? !options.expect.includes(response.status)
        : !(response.ok && response.status in route.responses)
    ) {
      const code = /^[\w.-]{1,60}$/.test(json?.code ?? "") ? json.code : ""
      throw Error(`${op} returned HTTP ${response.status} ${code} (request_id=${requestId})`)
    }
    if (op === "readAgentFile" && [409, 502].includes(response.status)) {
      console.log(
        JSON.stringify({
          target,
          agentName,
          op,
          requestId,
          at: Date.now(),
          status: response.status,
          body: json,
        })
      )
      assert.equal(
        json.code,
        response.status === 409 ? "agent_not_ready" : "filesystem_unavailable"
      )
    }
    covered.add(options.expect ? op + " (" + response.status + ")" : op)
    return json
  }
  const info = await api("getWorkspace")
  assert(
    info.id === id &&
      info.state === "ready" &&
      info.type === "general" &&
      info.capabilities.administer,
    "Expected ready General workspace with admin access"
  )
  assert(
    target === "byoc" ? info.installation_id : !info.installation_id && info.placement === "Hosted",
    "Wrong placement"
  )
  return { target, id, user, info, agentName, sandboxName, api, marker }
}

type Workspace = Awaited<ReturnType<typeof workspace>>
async function exercise(w: Workspace, other?: Workspace) {
  const { api, agentName, sandboxName, target } = w
  const cleanup: Cleanup = new Map()
  const test: Test = async (name, fn) => {
    const start = Date.now()
    let failure
    try {
      await fn()
    } catch (error) {
      failure = error instanceof Error ? error.message : "Unexpected error"
      process.exitCode = 1
    }
    console.log(
      JSON.stringify({
        target,
        agentName,
        name,
        start,
        durationMs: Date.now() - start,
        outcome: failure ? "fail" : "pass",
        failure,
      })
    )
    return !failure
  }
  async function sandbox() {
    let page_token = ""
    do {
      const page = await api("listSandboxes", {
        query: { limit: "100", ...(page_token && { page_token }) },
      })
      const match = page.sandboxes.find(
        (s: Sandbox) => s.name === sandboxName && s.scope === "Workspace"
      )
      if (match) return match
      page_token = page.next_page_token
    } while (page_token)
  }
  const agent = async () =>
    (await api("listAgents", { query: { agent_name: agentName } })).agents.find(
      (a: Agent) => a.name === agentName
    )
  const reference = { scope: "Workspace", name: sandboxName }
  let revision: string
  let inference: SandboxInference
  async function remove(op: string, options: Options) {
    await until(op, async () => {
      try {
        await api(op, { ...options, key: uuid() })
        return true
      } catch (error) {
        if (error instanceof Error && error.message.includes("409 configuration_unavailable"))
          return false
        throw error
      }
    })
  }
  async function setup() {
    const base_url = env(target.toUpperCase() + "_MODEL_URL")
    const model = {
      id: "zlab",
      display_name: "ZLab",
      capabilities: { attachment: false, reasoning: false, temperature: true, tool_call: true },
      modalities: { input: ["text"], output: ["text"] },
      limits: { context: 64000, output: 4096 },
    }
    const provider = await api("createInferenceProvider", {
      key: uuid(),
      body: {
        provider: {
          kind: "OpenAICompatible",
          catalog_provider: "custom",
          display_name: agentName,
          models: [model],
          openai_compatible: {
            base_url,
            allow_private_endpoint: target === "byoc" || new URL(base_url).protocol === "http:",
            auth_mode: "None",
            formats: [{ type: "Completions" }],
          },
          credentials: {},
        },
      },
    })
    const path = { providerName: provider.id }
    cleanup.set("provider", () =>
      remove("deleteInferenceProvider", { path, revision: provider.resource_version })
    )
    assert(provider.resource_version && provider.id && provider.scope === "Workspace")
    const selected = { provider: provider.id, model: model.id, scope: "Workspace" as const }
    inference = { default_model: selected, models: [selected] }
    const create = {
      key: uuid(),
      body: { name: sandboxName, inference, allowed_hosts: ["parity.example.com"] },
    }
    const saved = await api("createSandbox", create)
    revision = saved.revision
    cleanup.set("sandbox", async () => {
      await remove("deleteSandbox", { revision })
      await until("sandbox removal", async () => !(await sandbox()))
    })
    assert(saved.name === sandboxName && revision && saved.scope === "Workspace")
    assert.equal(
      (await api("createSandbox", create)).revision,
      revision,
      "Sandbox retry changed revision"
    )
    assert.equal((await sandbox())?.revision, revision)
    if (other) {
      await other.api("getInferenceProvider", {
        path,
        query: { scope: "Workspace" },
        expect: [403, 404],
      })
      const foreign = { name: "f-" + agentName, inference }
      const rejection = await other.api("createSandbox", {
        key: uuid(),
        body: foreign,
        expect: [400, 403, 404, 422],
      })
      assert(["invalid_request", "forbidden", "not_found"].includes(rejection.code))
      const list = await other.api("listSandboxes", { query: { limit: "100" } })
      assert(!list.sandboxes.some((s: Sandbox) => [sandboxName, foreign.name].includes(s.name)))
    }
  }
  async function edit() {
    const before = revision
    const body = {
      inference,
      packages: [],
      mcp_connection_refs: [],
      skills: [],
      allowed_hosts: ["parity.example.com", "edit.example.com"],
    }
    const saved = await api("updateSandbox", { body, key: uuid(), revision })
    revision = saved.revision
    assert(revision && revision !== before)
    await api("updateSandbox", {
      body: { ...body, allowed_hosts: [] },
      key: uuid(),
      revision: before,
      expect: [409, 412],
    })
    assert.deepEqual((await sandbox()).allowed_hosts.sort(), body.allowed_hosts.sort())
  }
  async function provision() {
    const create = { body: { name: agentName, sandbox: reference }, key: uuid() }
    const saved = await api("createAgent", create)
    assert(saved.name === agentName && saved.created_at)
    cleanup.set("agent", async () => {
      await api("deleteAgent", { query: { created_at: saved.created_at } })
      await until("agent removal", async () => !(await agent()))
    })
    assert.equal(
      (await api("createAgent", create)).created_at,
      saved.created_at,
      "Agent retry changed identity"
    )
    const current = await agent()
    assert.deepEqual(current?.sandbox, reference)
    if (other) {
      const path = { agentName }
      assert.equal(
        (await other.api("listAgents", { query: { agent_name: agentName } })).agents.length,
        0
      )
      await other.api("getAgentOwner", { path, expect: [403, 404] })
      await other.api("listSecrets", { path, expect: [403, 404] })
    }
  }
  try {
    if (!(await test("setup", setup))) return
    if (selection === "all" || selection === "sandbox") await test("sandbox", edit)
    if (selection === "sandbox") return
    if (!(await test("provision", provision))) return
    await journeys(w, other, test, cleanup)
  } finally {
    for (const [kind, fn] of [...cleanup].reverse()) await test("cleanup " + kind, fn)
  }
}

async function journeys(w: Workspace, other: Workspace | undefined, test: Test, cleanup: Cleanup) {
  const { api, agentName, id, user, info, marker } = w
  const selected = (name: string) => selection === "all" || selection === name
  if (selected("agent")) {
    await test("owner", async () => {
      const owner = await api("getAgentOwner")
      assert(
        owner.agent_name === agentName &&
          owner.owner_user_id === user &&
          owner.creator_user_id === user
      )
      assert.deepEqual((await api("listAgentShares")).shares, [])
    })
    await test("watch reconnect", async () => {
      for (let i = 0; i < 2; i++) {
        const event = await api("watchAgents", { body: { agent_names: [agentName] } })
        assert.deepEqual(
          event.agents.map((a: Agent) => a.name),
          [agentName]
        )
      }
    })
  }
  if (selected("history"))
    await test("event trail", async () => {
      const event = await until(
        "agent creation event",
        async () => {
          const { events } = await api("listEventTrailEvents", {
            body: { filters: [], limit: 100 },
          })
          return events.find(
            (e: EventTrailEvent) =>
              e.target.id === agentName && e.target.type === "agent" && e.action === "agent.create"
          )
        },
        20
      )
      assert(event.actor.id === user && event.workspace.id === id)
      const path = { eventId: event.id }
      assert.equal((await api("getEventTrailEvent", { path })).id, event.id)
      if (other) await other.api("getEventTrailEvent", { path, expect: [403, 404] })
    })
  if (selected("dashboard"))
    await test("dashboard", async () => {
      const path = { dashboardName: "volume", widgetName: "count" }
      const widget = {
        name: "count",
        title: "Count",
        kind: "line",
        mode: "temporal",
        width: "full",
        series: [{ name: "orders", label: "Orders", aggregation: "sum" }],
        columns: [],
        thresholds: [],
      }
      const body = { name: path.dashboardName, title: "Volume", widgets: [widget] }
      const saved = await api("createDashboard", { key: uuid(), body })
      let revision = saved.revision
      cleanup.set("dashboard", () => api("deleteDashboard", { path, query: { revision } }))
      const read = await api("getDashboard", { path })
      assert(read.agent_name === agentName && read.revision === saved.revision)
      if (other)
        await other.api("getDashboard", { path: { ...path, agentName }, expect: [403, 404] })
      const time = Date.now()
      const publish = {
        key: uuid(),
        path,
        body: {
          data_revision: read.widgets[0].data_revision,
          records: [{ recorded_at: new Date(time).toISOString(), values: [7] }],
        },
      }
      await api("publishDashboardData", publish)
      await api("publishDashboardData", publish)
      const result = await api("queryDashboard", {
        path,
        body: {
          from: new Date(time - 60000).toISOString(),
          to: new Date(time + 60000).toISOString(),
        },
      })
      assert.equal(result.widgets[0].status, "ok")
      assert.equal(
        result.widgets[0].points.reduce(
          (sum: number, p: DashboardTimePoint) => sum + (p.values[0] ?? 0),
          0
        ),
        7
      )
      const edit = { path, query: { revision }, body: { ...body, title: "Updated" } }
      revision = (await api("updateDashboard", { ...edit, key: uuid() })).revision
      assert(revision && revision !== saved.revision)
      await api("updateDashboard", { ...edit, body, key: uuid(), expect: [409] })
      assert.equal((await api("getDashboard", { path })).title, "Updated")
    })
  if (selection === "dashboard") return
  const status = async () => {
    const { agents } = await api("listAgents", { query: { agent_name: agentName } })
    assert.equal(agents.length, 1)
    return agents[0].status
  }
  const awake = await test("wake", async () => {
    await api("wakeAgent")
    await api("wakeAgent")
    await until("idle agent", async () => (await status()) === "IDLE", 120)
  })
  const path = "parity.txt"
  async function fileReady(phase: string) {
    await test("filesystem after " + phase, async () => {
      const initial = phase === "wake"
      const start = Date.now()
      let interrupted = false
      let unavailable = false
      let stable = 0
      let readyMs = 0
      do {
        const before = await status()
        const result = await api("readAgentFile", {
          query: { path },
          expect: [initial ? 404 : 200, 409, 502],
        })
        const after = await status()
        const elapsed = Date.now() - start
        const pending =
          result.code === "filesystem_unavailable" || result.code === "agent_not_ready"
        if (pending) {
          unavailable ||= result.code === "filesystem_unavailable"
          console.log(
            JSON.stringify({
              target: w.target,
              agentName,
              phase,
              elapsed,
              before,
              after,
              code: result.code,
            })
          )
        } else if (initial) assert.equal(result.code, "not_found")
        else assert.equal(result.content, agentName)
        if (before !== "IDLE" || after !== "IDLE" || pending) {
          interrupted = true
          stable = 0
        } else {
          if (++stable === 1) readyMs = elapsed
          if (initial || (stable >= 3 && (interrupted || elapsed >= 12000))) {
            console.log(
              JSON.stringify({ target: w.target, agentName, phase, interrupted, readyMs })
            )
            assert(!unavailable, "Filesystem returned HTTP 502 before recovering")
            return
          }
        }
        await Bun.sleep(600)
      } while (Date.now() - start < 120000)
      throw Error("Filesystem did not recover")
    })
  }
  let fileCreated = false
  if (selected("agent") || selected("credential")) {
    await fileReady("wake")
    fileCreated = await test("file", async () => {
      const file = await api("createAgentFile", { body: { path } })
      await api("writeAgentFile", {
        body: { path, expected_version: file.version, content: agentName },
      })
      const read = await api("readAgentFile", { query: { path } })
      assert.equal(read.content, agentName)
      assert.notEqual(read.version, file.version)
      if (other)
        await other.api("readAgentFile", {
          path: { agentName },
          query: { path },
          expect: [403, 404],
        })
    })
  }
  async function download(url: string, status: number, range?: string) {
    const response = await fetch(new URL(url, env("GATEWAY_URL")), {
      redirect: "error",
      signal: AbortSignal.timeout(30000),
      headers: range ? { Range: range } : {},
    }).catch((error) => {
      const code = /^[A-Z_]+$/.test(error.code ?? "") ? error.code : "network failure"
      throw Error("Artifact download failed with " + code)
    })
    assert.equal(response.status, status, "Artifact download returned HTTP " + response.status)
    return response.text()
  }
  async function verifyStepFiles(path: { scope: string; scopeId: string }) {
    const { steps } = await api("getSteps", { path, query: { detail: "true" } })
    assert.deepEqual(
      steps.map((s: RunStep) => s.status),
      ["Succeeded", "Succeeded"],
      "Both producer and consumer must succeed"
    )
    assert.equal(steps.find((s: RunStep) => s.name === "consume")?.result?.trim(), "az25-local")
    const step_id = steps.find((s: RunStep) => s.name === "produce").id
    const body = { step_id, output: "source.txt" }
    if (other)
      await other.api("createRunFileDownload", {
        path: { ...path, agentName },
        body,
        expect: [403, 404],
      })
    const output = await api("createRunFileDownload", { path, body })
    assert((await download(output.url, 200)) === "az25-local", "Wrong step output bytes")
    assert((await download(output.url, 206, "bytes=1-")) === "z25-local", "Wrong resumed output")
    const log = await api("createRunFileDownload", { path, body: { step_id, log: true } })
    assert((await download(log.url, 200)).includes("az25-local"), "Missing producer log")
    return output.url
  }
  if (selected("workflow"))
    await test("workflow", async () => {
      const path = { workflowName: "check" }
      const node = {
        name: "check",
        instructions: "AZ44-WORKFLOW Produce source.txt and verify its contents.",
        goal: "Return a confirmation",
        done_criteria: "Confirmed",
      }
      const saved = await api("createWorkflow", {
        key: uuid(),
        body: {
          workflow_name: path.workflowName,
          title: "Check",
          summary: "Parity",
          nodes: [node],
          edges: [],
        },
      })
      cleanup.set("workflow", () =>
        api("deleteWorkflows", { key: uuid(), body: { workflow_names: [path.workflowName] } })
      )
      assert.equal(saved.agent_name, agentName)
      const definition = await api("getWorkflow", { path })
      assert.equal(definition.nodes[0].instructions, node.instructions)
      if (other)
        await other.api("getWorkflow", { path: { ...path, agentName }, expect: [403, 404] })
      const schedule = await api("createWorkflowSchedule", {
        path,
        key: uuid(),
        body: { name: agentName, schedule: "0 0 * * *", time_zone: "UTC", suspend: true },
      })
      cleanup.set("schedule", () =>
        api("deleteWorkflowSchedule", { path: { ...path, scheduleName: schedule.name } })
      )
      assert.equal(
        (await api("listWorkflowSchedules", { path })).workflow_schedules.filter(
          (s: WorkflowSchedule) => s.name === agentName && s.suspend
        ).length,
        1
      )
      const start = { path, key: uuid(), body: { timeout_seconds: 120 } }
      const run = await api("startWorkflowRun", start)
      const runPath = { ...path, runName: run.name }
      cleanup.set("run", () => api("deleteWorkflowRun", { path: runPath }))
      assert.equal((await api("startWorkflowRun", start)).name, run.name)
      const runs = await until("indexed run", async () => {
        const list = (await api("listWorkflowRuns", { path })).workflow_runs
        return list.length && list
      })
      assert.deepEqual(
        runs.map((r: WorkflowRunSummary) => r.name),
        [run.name]
      )
      const detail = () => api("getWorkflowRun", { path: runPath })
      assert.equal((await detail()).agent_name, agentName)
      await api("cancelWorkflowRun", { path: runPath })
      await until("confirmed cancellation", async () => (await detail()).status === "Canceled")

      const completed = await api("startWorkflowRun", {
        path,
        key: uuid(),
        body: { timeout_seconds: 240 },
      })
      const filesPath = { ...path, runName: completed.name }
      const remove = () => api("deleteWorkflowRun", { path: filesPath })
      cleanup.set("workflow files", remove)
      await until(
        "workflow steps",
        async () => {
          const { status } = await api("getWorkflowRun", { path: filesPath })
          if (status === "Pending" || status === "Running") return false
          assert.equal(status, "Succeeded")
          return true
        },
        270
      )
      const url = await verifyStepFiles({ scope: "workflow", scopeId: completed.name })
      await remove()
      cleanup.delete("workflow files")
      if (url.startsWith("/api/downloads?")) await download(url, 404, "bytes=1-")
    })
  if (!awake) return
  if (selected("agent"))
    await test("native", async () => {
      const list = (await api("credential.list")).data
      assert(Array.isArray(list) && list.length === 0, "Expected an empty native credential list")
      const invalid = await api("rpc.call", {
        path: { rpcID: "opencode.goal", method: "unsupported" },
        body: { input: {} },
        expect: [400],
      })
      assert.equal(invalid.type, "rpc.method_not_found")
    })
  for (const name of ["chat", "steps", "stop"]) {
    if (!selected(name) && !(name === "chat" && selected("history"))) continue
    let sessionID = ""
    await test(name, async () => {
      const [model] = await api("listAgentModelCatalog")
      assert(model?.provider_id && model.model_id === "zlab", "Expected synthetic model")
      const session = await api("session.create", { body: { title: agentName + " " + name } })
      sessionID = session.data.id
      const path = { sessionId: sessionID, sessionID }
      assert.equal((await api("session.get", { path })).data.id, sessionID)
      if (other)
        await other.api("session.get", { path: { ...path, agentName }, expect: [403, 404] })
      const text = (name === "chat" ? "Reply briefly " : "AZ25-DAG ") + agentName
      const content = {
        text,
        attachments: [],
        model: { providerID: model.provider_id, modelID: model.model_id },
      }
      const body = { id: uuid(), delivery: "queue", content }
      const first = await api("submitChatInput", { path, body })
      const retry = await api("submitChatInput", { path, body })
      assert(
        first.id === body.id &&
          retry.id === body.id &&
          first.author.id === user &&
          retry.created_at === first.created_at
      )
      await api("submitChatInput", {
        path,
        body: { ...body, content: { ...content, text: "changed" } },
        expect: [409],
      })
      await until("indexed session", async () => {
        const { sessions } = await api("listChatSessions", { query: { agent_name: agentName } })
        return sessions.some(
          (s: ChatSession) => s.session_id === sessionID && s.agent_name === agentName
        )
      })
      const scope = { scope: "chat", scopeId: sessionID }
      if (name === "stop") {
        const steps = async () => (await api("getSteps", { path: scope })).steps
        await until(
          "active steps",
          async () =>
            (await steps()).some((s: RunStep) => ["Queued", "Running"].includes(s.status)),
          45
        )
        const draft = await api("submitChatInput", {
          path,
          body: { ...body, id: uuid(), content: { ...content, text: "queued" } },
        })
        const editPath = { ...path, inputId: draft.id }
        const edit = {
          action: "edit",
          revision: draft.revision,
          content: { ...content, text: "edited" },
        }
        const edited = await api("updateChatInput", { path: editPath, body: edit })
        assert(edited.revision > draft.revision && edited.content.text === "edited")
        await api("updateChatInput", { path: editPath, body: edit, expect: [409] })
        await api("updateChatInput", {
          path: editPath,
          body: { action: "remove", revision: edited.revision },
        })
        const stopped = await api("session.interrupt", { path, expect: [200, 503] })
        assert(typeof stopped.interrupted === "boolean" || stopped.code === "stop_pending")
        await until("settled stop", async () => {
          const state = await api("listChatInputs", { path })
          return !state.stopping && !state.steps_active && !state.remote?.active
        })
        const results = await steps()
        assert(results.some((s: RunStep) => s.status === "Canceled"))
        assert(!results.some((s: RunStep) => ["Queued", "Running"].includes(s.status)))
        return
      }
      const messages = await until(
        "synthetic model response",
        async () => {
          const { data } = await api("session.message.list", { path })
          assert(!data.some((m: Message) => m.type === "assistant" && m.error), "Model call failed")
          return (
            data.some(
              (m: Message) =>
                m.type === "assistant" &&
                m.finish === "stop" &&
                m.content?.some(
                  (p) => p.type === "text" && p.text?.trim() === "Synthetic local response."
                )
            ) && data
          )
        },
        name === "steps" ? 180 : 60
      )
      assert.equal(
        messages.filter((m: Message) => m.type === "user" && m.text?.includes(text)).length,
        1
      )
      if (name === "steps") await verifyStepFiles(scope)
    })
    if (name === "chat" && selected("history") && sessionID)
      await test("lens", async () => {
        const trace = await until(
          "Lens trace",
          async () => (await api("listTraceSessions", { path: { sessionID } })).trace_sessions[0],
          45
        )
        assert(trace.session_id === sessionID && trace.agent_name === agentName)
        const path = { sessionID, traceID: trace.trace_id }
        const { spans } = await api("listSpans", { path })
        assert(spans.length > 0)
        const detail = await api("getSpanDetail", { path: { ...path, spanID: spans[0].span_id } })
        assert.equal(detail.span.span_id, spans[0].span_id)
        assert(!detail.gap && detail.payload)
      })
  }
  if (selected("tools"))
    await test("tools", async () => {
      const path = { toolName: "parity_echo" }
      const tool = {
        name: path.toolName,
        description: "Return a fixed test string",
        language: "bash",
        filename: "echo.sh",
        script: "echo parity",
        inputs: [],
      }
      const list = () => api("listAgentTools")
      const before = await list()
      assert.equal(before.tools.length, 0)
      await api("createAgentTool", { body: { resource_version: before.resource_version, tool } })
      assert.equal((await api("getAgentTool", { path })).script, tool.script)
      if (other)
        await other.api("getAgentTool", { path: { ...path, agentName }, expect: [403, 404] })
      await api("deleteAgentTool", {
        path,
        query: { resource_version: before.resource_version },
        expect: [409],
      })
      const current = await list()
      assert.equal(current.tools[0].name, path.toolName)
      await api("deleteAgentTool", { path, query: { resource_version: current.resource_version } })
      assert.equal((await list()).tools.length, 0)
    })
  if (selected("credential"))
    await test("credential", async () => {
      const key = "PARITY_SECRET"
      const hosts = ["parity.example.com"]
      const find = async () =>
        (await api("listSecrets")).items.find((item: SecretListItem) => item.key === key)
      async function submit(purpose: "create" | "replace", expected_revision?: string) {
        const credentialId = uuid()
        const prepared = await api("prepareSecretCredential", {
          body: {
            id: credentialId,
            purpose,
            key,
            expected_revision,
            ...(purpose === "create" && { hosts }),
          },
        })
        const envelope = await sealCredential({
          credential: { value: marker + purpose },
          prepared,
          expected: {
            configuration: { agent: agentName, key, hosts },
            kind: "agent_secret",
            purpose,
            installationId: info.installation_id,
            workspaceId: id,
          },
        })
        const path = { credentialId }
        for (let i = 0; i < 2; i++)
          assert.equal(
            (await api("submitSecretCredential", { path, body: { envelope } })).id,
            credentialId
          )
        await until("encrypted credential activation", async () => {
          const state = await api("getSecretCredential", { path })
          return (
            state.id === credentialId &&
            state.state === "active" &&
            state.stored_at &&
            state.activated_at
          )
        })
        return { path, body: { envelope } }
      }
      const original = info.installation_id ? await submit("create") : undefined
      if (!original) await api("putSecret", { body: { type: "static", key, hosts, value: marker } })
      const remove = async () => {
        await api("deleteSecret", { body: { keys: [key] } })
        await until("secret removal", async () => !(await find()))
      }
      cleanup.set("secret", remove)
      if (fileCreated) await fileReady("create")
      const item = await until(
        "ready secret",
        async () => {
          const item = await find()
          return item?.status === "ready" && item
        },
        150
      )
      assert.deepEqual(item.hosts, hosts)
      assert(!("value" in item))
      if (original) {
        const replacement = await submit("replace", original.path.credentialId)
        if (fileCreated) await fileReady("rotate")
        assert.notEqual(replacement.path.credentialId, original.path.credentialId)
        assert.equal((await api("submitSecretCredential", original)).state, "replaced")
        assert.equal((await api("getSecretCredential", { path: replacement.path })).state, "active")
        await api("submitSecretCredential", {
          path: original.path,
          body: replacement.body,
          expect: [409],
        })
      }
      await remove()
      cleanup.delete("secret")
      if (fileCreated) await fileReady("delete")
    })
}
const workspaces = await Promise.all(targets.map(workspace))
for (const w of workspaces)
  await exercise(
    w,
    workspaces.find((other) => other.id !== w.id)
  )
for (const [target, ops] of seen)
  console.log(JSON.stringify({ target, operations: [...ops].sort() }))
