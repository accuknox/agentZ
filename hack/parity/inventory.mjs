import assert from "node:assert/strict"
import { execFileSync } from "node:child_process"
import { readdirSync, readFileSync } from "node:fs"
import agentClient from "../../opencode/config/openapi-ts.config.mjs"

const read = (path) => readFileSync(new URL("../../" + path, import.meta.url), "utf8")
function index(schema) {
  const { paths } = Bun.YAML.parse(schema)
  const operations = new Map()
  for (const [path, item] of Object.entries(paths)) {
    for (const [verb, operation] of Object.entries(item)) {
      const id = operation.operationId
      if (!id) continue
      assert(!operations.has(id), "Duplicate operation " + id)
      operations.set(id, { path, method: verb.toUpperCase(), responses: operation.responses })
    }
  }
  return operations
}

export const operations = index(read("openapi/gateway.yaml"))

if (import.meta.main) {
  const classes = new Map()
  for (const [group, ids] of Object.entries(Bun.YAML.parse(read("hack/openapi/operations.yaml")))) {
    for (const id of ids) {
      assert(!classes.has(id), "Duplicate classification " + id)
      classes.set(id, group)
    }
  }
  for (const id of operations.keys()) assert(classes.has(id), "Unclassified API operation " + id)
  for (const id of classes.keys()) assert(operations.has(id), "Missing generated operation " + id)

  const base = "336a0a304101f287128f9cd7427add389fb8e2b2"
  const git = (...args) =>
    execFileSync("git", args, { encoding: "utf8", maxBuffer: 8 * 1024 * 1024 })
  const original = index(git("show", base + ":openapi/gateway.yaml"))
  const reviewedClasses = new Set([
    "nativeSecrets",
    "diagnostics",
    "automation",
    "tickets",
    "nativeNetwork",
    "nativeSpace",
    "rpc",
  ])
  const reviewedLive = new Set([
    "experimental.browser.tunnel",
    "experimental.mcp.client",
    "experimental.machine.link",
    "experimental.config.update",
  ])
  const added = new Set(operations.keys())
  const retired = []
  const review = {}
  let native = 0
  for (const [id, { method, path }] of original) {
    if (path.startsWith("/api/opencode/")) native++
    if (!added.delete(id)) {
      retired.push(id)
      continue
    }
    assert.equal(operations.get(id).path, path, id)
    assert.equal(operations.get(id).method, method, id)
    if (reviewedClasses.has(classes.get(id)) || reviewedLive.has(id)) review[id] = classes.get(id)
  }
  assert.deepEqual([original.size - native, native, Object.keys(review).length], [211, 193, 42])
  assert.deepEqual(retired.sort(), [
    "createInferenceProviderOAuthTicket",
    "reauthenticateInferenceProviderOAuthTicket",
  ])
  assert(
    added.has("startInferenceProviderAuthorization") &&
      added.has("startInferenceProviderReauthorization")
  )
  for (const id of added) assert(!operations.get(id).path.startsWith("/api/opencode/"), id)

  const files = (dir) =>
    readdirSync(new URL("../../opencode/config/" + dir, import.meta.url))
      .filter((name) => /^[\w-]+\.ts$/.test(name))
      .map((name) => name.slice(0, -3))
      .sort()
  const plugins = files("plugins")
  assert.deepEqual(plugins, [
    "browser",
    "file-analysis",
    "inference",
    "memory-context",
    "script-tools",
    "sender-context",
    "tools",
  ])
  const tools = git("ls-tree", "--name-only", base + ":opencode/config/tools")
    .split("\n")
    .filter((name) => /^[\w-]+\.ts$/.test(name))
    .map((name) => name.slice(0, -3))
  assert.equal(tools.length, 27)
  tools.push("update_dashboard", "query_dashboard")
  assert.deepEqual(files("tools"), tools.sort())
  const registry = read("opencode/config/plugins/tools.ts")
  const bindings = new Map(
    [...registry.matchAll(/import (\w+) from "\.\.\/tools\/(\w+)"/g)].map(([, name, file]) => [
      name,
      file,
    ])
  )
  const entries = registry.match(/const all = \[([\s\S]*?)\]/)[1]
  assert.deepEqual(
    [...entries.matchAll(/^\s*(\w+)/gm)].map(([, name]) => bindings.get(name)).sort(),
    tools
  )
  const browserTools = [
    ...read("opencode/config/plugins/browser.ts").matchAll(
      /^\s*(?:name: ")?(preview_\w+)(?=:|",)/gm
    ),
  ]
    .map(([, name]) => name)
    .sort()
  const baseline = read("hack/opencode/restart.mjs").match(/const browser = \[([\s\S]*?)\]/)[1]
  assert.deepEqual(
    browserTools,
    [...baseline.matchAll(/"(preview_\w+)"/g)].map(([, name]) => name).sort()
  )

  const rpc = read("internal/native/route.go").match(/var RPC = [^{]+\{([\s\S]*?)\n\}/)[1]
  const methods = Object.fromEntries(
    [...rpc.matchAll(/"([^"]+)":\s*\{([^}]+)\}/g)].map(([, domain, list]) => [
      domain,
      JSON.parse("[" + list + "]"),
    ])
  )
  assert.deepEqual(methods, {
    "opencode.goal": ["get"],
    "experimental.browser": [
      "attach",
      "state",
      "command",
      "result",
      "tunnel.ticket",
      "tunnel.grant",
      "tunnel.open",
      "tunnel.read",
      "tunnel.write",
      "tunnel.close",
    ],
  })
  const management = [...operations.values()]
    .filter((o) => !o.path.startsWith("/api/opencode/"))
    .map((o) => o.method + " " + o.path)
  const placed = new Set(
    [
      ...read("internal/gateway/agentplacement.go").matchAll(/"([A-Z]+ \/api\/[^"]+)":\s*true/g),
    ].map(([, route]) => route)
  )
  assert(placed.size, "Missing customer cluster agent route registry")
  const unlistedAgentRoutes = Object.fromEntries(
    [...operations]
      .filter(
        ([, { path, method }]) =>
          path.includes("{agentName}") &&
          !path.startsWith("/api/opencode/") &&
          !placed.has(method + " " + path)
      )
      .map(([id]) => [id, classes.get(id)])
  )
  const clients = {}
  for (const [dir, expected] of [
    ["web", management],
    ["opencode/config", agentClient.parser.filters.operations.include],
  ]) {
    const source = read(dir + "/lib/gateway/client/sdk.gen.ts")
    const routes = [...source.matchAll(/\?\? client\)\.(?:sse\.)?(\w+)<[^]*?url: "([^"]+)"/g)].map(
      ([, method, path]) => method.toUpperCase() + " " + path
    )
    assert.deepEqual(routes.sort(), [...expected].sort(), dir + " generated SDK")
    for (const route of routes) assert(management.includes(route), route)
    clients[dir] = routes.length
  }
  const runtime = JSON.parse(read("opencode/config/package.json")).devDependencies[
    "@opencode/plugin"
  ]
  assert.equal(JSON.parse(read("web/package.json")).dependencies["@opencode/client"], runtime)
  const streams = [...operations]
    .filter(
      ([id, { responses }]) =>
        classes.get(id) === "bytes" || JSON.stringify(responses).includes("text/event-stream")
    )
    .map(([id]) => id)
  console.log(
    JSON.stringify(
      {
        management: management.length,
        native,
        runtime,
        clients,
        retired,
        added: [...added],
        review,
        unlistedAgentRoutes,
        plugins,
        tools,
        browserTools,
        methods,
        streams,
      },
      null,
      2
    )
  )
}
