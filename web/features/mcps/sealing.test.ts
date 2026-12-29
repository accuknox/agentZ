import assert from "node:assert/strict"
import { test } from "node:test"
import { serverURL } from "./sealing"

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
