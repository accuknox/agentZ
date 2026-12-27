import assert from "node:assert/strict"
import { test } from "node:test"
import { credentialDestination, serverURL } from "./sealing"

test("matches the address a cluster stores", () => {
  assert.equal(
    serverURL(" https://MCP.Corp.internal:443/Team/mcp?x=1 "),
    "https://mcp.corp.internal/Team/mcp?x=1"
  )
  assert.equal(
    serverURL("https://tools.team.svc.cluster.local:8443"),
    "https://tools.team.svc.cluster.local:8443"
  )
})

test("names everything that decides where a credential goes", () => {
  const location = { header: { name: "Authorization", prefix: "Bearer" } }
  const endpoint = {
    headers: {},
    insecure_skip_verify: false,
    url: "https://mcp.corp.internal/mcp",
  }
  assert.deepEqual(credentialDestination({ endpoint, location, name: "tracker" }), {
    headers: undefined,
    insecure_skip_verify: undefined,
    location,
    name: "tracker",
    url: "https://mcp.corp.internal/mcp",
  })
  const changed = { ...endpoint, headers: { "X-Team": "core" }, insecure_skip_verify: true }
  const destination = credentialDestination({ endpoint: changed, location, name: "tracker" })
  assert.deepEqual(destination.headers, { "X-Team": "core" })
  assert.equal(destination.insecure_skip_verify, true)
})
