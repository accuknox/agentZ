// Run with bun after installing opencode/config dependencies. Use synthetic data only.
import assert from "node:assert/strict"
import { mkdtempSync, mkdirSync, writeFileSync, rmSync, symlinkSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"

const runtime = join(import.meta.dir, "../../opencode/config")
const manifest = await Bun.file(join(runtime, "package.json")).json()
const version = manifest.devDependencies["@opencode/plugin"]
assert.equal(
  Bun.spawnSync(["opencode", "--version"]).stdout.toString().trim(),
  "opencode v" + version
)

const local =
  "analyze_file edit glob grep question read shell skill subagent webfetch websearch write execute".split(
    " "
  )
const gateway = [
  "report_progress",
  "memory",
  "journal",
  "create_workflow",
  "get_workflow",
  "list_workflows",
  "delete_workflows",
  "list_workflow_runs",
  "get_workflow_run",
  "start_workflow_run",
  "cancel_workflow_run",
  "set_workflowrun_status",
  "create_workflow_schedule",
  "update_workflow_schedule",
  "delete_workflow_schedule",
  "list_workflow_schedules",
  "run_steps",
  "get_steps",
  "wait_steps",
  "cancel_steps",
  "artifact_get",
  "artifact_put",
  "create_dashboard",
  "get_dashboard",
  "query_dashboard",
  "update_dashboard",
  "list_dashboards",
  "delete_dashboard",
  "publish_dashboard_data",
]
const browser = [
  "preview_act",
  "preview_back",
  "preview_close",
  "preview_dialog",
  "preview_evaluate",
  "preview_forward",
  "preview_navigate",
  "preview_open",
  "preview_recording_start",
  "preview_recording_stop",
  "preview_reload",
  "preview_snapshot",
  "preview_status",
  "preview_wait_for",
]

const home = mkdtempSync(join(tmpdir(), "agentz-opencode-"))
const config = join(home, ".config/opencode")
const password = crypto.randomUUID()
const token = crypto.randomUUID()
const marker = crypto.randomUUID()
const calls = []
const authenticated = []
let boot = 0
const lab = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(req) {
    const path = new URL(req.url).pathname
    if (path === "/api/workflow/coder") {
      authenticated.push(req.headers.get("Authorization") === "Bearer " + token)
      return Response.json([])
    }
    if (path !== "/v1/chat/completions") return new Response(null, { status: 404 })
    const body = await req.json()
    if (!JSON.stringify(body.messages).includes(marker)) return new Response(null, { status: 400 })
    const names = body.tools?.map((t) => t.function.name) ?? []
    calls.push({ boot, names })

    if (boot === 1 && calls.length === 1) {
      const delta = {
        role: "assistant",
        tool_calls: [
          {
            index: 0,
            id: "call_test",
            type: "function",
            function: { name: "list_workflows", arguments: "{}" },
          },
        ],
      }
      const packet = {
        id: "test",
        object: "chat.completion.chunk",
        created: 1,
        model: "test",
        choices: [{ index: 0, delta, finish_reason: "tool_calls" }],
      }
      return new Response("data: " + JSON.stringify(packet) + "\n\ndata: [DONE]\n\n", {
        headers: { "Content-Type": "text/event-stream" },
      })
    }
    // Keep generation in flight until the service is killed.
    await new Promise((resolve) => req.signal.addEventListener("abort", resolve))
    return new Response()
  },
})
const env = {
  PATH: process.env.PATH,
  HOME: home,
  XDG_CONFIG_HOME: join(home, ".config"),
  OPENCODE_DISABLE_PROJECT_CONFIG: "1",
  OPENCODE_DISABLE_MODELS_FETCH: "1",
  OPENCODE_DISABLE_AUTOUPDATE: "true",
  OPENCODE_PASSWORD: password,
  OPENCODE_DB: "opencode.db",
  AGENTZ_AGENT_NAME: "coder",
  AGENTZ_WORKSPACE_TYPE: "general",
  AGENTZ_BROWSER_TOKEN_PATH: join(home, "browser-token"),
  AGENTZ_GATEWAY_URL: lab.url.origin,
  AGENTZ_GATEWAY_TOKEN_PATH: join(home, "token"),
}
const port = Bun.serve({ port: 0, hostname: "127.0.0.1", fetch: () => new Response() })
const origin = port.url.origin
await port.stop()
async function request(path, payload, authorized = true) {
  const headers = { "Content-Type": "application/json" }
  if (authorized) headers.Authorization = "Basic " + btoa("opencode:" + password)
  return fetch(origin + "/api/" + path, {
    method: payload ? "POST" : "GET",
    body: JSON.stringify(payload),
    headers,
    signal: AbortSignal.timeout(10000),
  })
}
async function wait(until) {
  for (let i = 0; i < 150; i++) {
    if (await until()) return
    await Bun.sleep(100)
  }
  throw new Error("timed out: " + until)
}
async function run(check) {
  boot++
  const proc = Bun.spawn(
    ["opencode", "serve", "--service", "--hostname", "127.0.0.1", "--port", new URL(origin).port],
    { env, cwd: home, stdout: "ignore", stderr: "inherit" }
  )
  try {
    await check()
  } finally {
    proc.kill(9)
    await proc.exited
  }
}
try {
  mkdirSync(config, { recursive: true })
  symlinkSync(join(runtime, "plugins"), join(config, "plugins"))
  writeFileSync(join(home, "token"), token)
  writeFileSync(join(config, "service.json"), JSON.stringify({ password }))
  writeFileSync(
    join(config, "opencode.json"),
    JSON.stringify({
      model: "lab/test",
      provider: {
        lab: {
          name: "Lab",
          npm: "@ai-sdk/openai-compatible",
          options: { baseURL: lab.url.origin + "/v1" },
          models: { test: { name: "Test", limit: { context: 128000, output: 4096 } } },
        },
      },
    })
  )
  await run(async () => {
    await wait(async () => {
      const response = await request("plugin").catch(() => null)
      if (!response?.ok) return false
      const plugins = await response.json()
      if (plugins.data.length === 0) return false
      assert.deepEqual(
        plugins.data
          .map((p) => p.id)
          .filter((id) => id.startsWith("agentz."))
          .sort(),
        [
          "agentz.browser",
          "agentz.file-analysis",
          "agentz.inference",
          "agentz.memory-context",
          "agentz.script-tools",
          "agentz.sender-context",
          "agentz.tools",
        ]
      )
      return true
    })
    assert.equal((await request("plugin", undefined, false)).status, 401)
    for (const [path, type] of [
      ["example/unknown", "rpc.unavailable"],
      ["opencode.goal/unknown", "rpc.method_not_found"],
      ["experimental.browser/unknown", "rpc.method_not_found"],
      ["opencode.goal/get", "rpc.invalid_input"],
    ]) {
      const failure = await request("rpc/" + path, {})
      assert.equal(failure.status, 400)
      assert.equal((await failure.json()).type, type)
    }
    const session = await (await request("session", { title: "Restart check" })).json()
    const response = await request("session/" + session.data.id + "/prompt", {
      id: "msg_123456789abcdef",
      text: marker,
      delivery: "queue",
    })
    assert.equal(response.status, 200)
    await wait(() => calls.length >= 2)
    assert.deepEqual(authenticated, [true])
  })
  await run(async () => {
    await wait(() => calls.some((c) => c.boot === 2))
    assert.ok((await request("plugin")).ok)
  })
  delete env.AGENTZ_GATEWAY_TOKEN_PATH
  delete env.AGENTZ_BROWSER_TOKEN_PATH
  await run(async () => {
    await wait(() => calls.some((c) => c.boot === 3))
    assert.deepEqual(calls.at(-1).names.sort(), local.sort())
    // Exercise the upstream credential response only in the disposable home.

    const markerKey = crypto.randomUUID()
    const create = await request("credential", {
      integrationID: "lab",
      value: { type: "key", key: markerKey },
    })
    assert.equal(create.status, 200)
    const entries = await (await request("credential")).json()
    assert.ok(
      entries.data.some((entry) => entry.value?.key === markerKey),
      "Recheck credential.list handling if OpenCode starts redacting keys"
    )
  })
  assert.deepEqual(
    calls.map((c) => c.boot),
    [1, 1, 2, 3]
  )
  for (const call of calls.slice(0, 3))
    assert.deepEqual(call.names.sort(), [...local, ...gateway, ...browser].sort())
  assert.deepEqual(authenticated, [true])
  console.log(
    "OpenCode",
    version,
    "one direct native prompt, model calls by boot",
    calls.map((c) => c.boot),
    "tool calls",
    authenticated.length
  )
} finally {
  await lab.stop(true)
  rmSync(home, { recursive: true, force: true })
}
