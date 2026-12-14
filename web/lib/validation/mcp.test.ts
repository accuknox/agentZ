import assert from "node:assert/strict"
import { test } from "node:test"
import { mcpFormSchema, type McpFormInput } from "./mcp"

const input: McpFormInput = {
  name: "deepwiki",
  endpoint_url: "https://mcp.deepwiki.com/mcp",
  extra_headers: [],
  auth_mode: "none",
  oauth_scopes: "",
}

test("an MCP connection without authentication needs no credentials", () => {
  assert.ok(mcpFormSchema.safeParse(input).success)
})

test("a bearer MCP connection still requires its token", () => {
  assert.equal(mcpFormSchema.safeParse({ ...input, auth_mode: "bearer" }).success, false)
})
