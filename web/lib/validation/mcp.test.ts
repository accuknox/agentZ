import assert from "node:assert/strict"
import { test } from "node:test"
import { mcpFormSchema, parseMcpForm, type McpFormInput } from "./mcp"

const input: McpFormInput = {
  name: "deepwiki",
  endpoint_url: "https://mcp.deepwiki.com/mcp",
  extra_headers: [],
  auth_mode: "none",
  oauth_scopes: "",
}

test("an MCP connection without authentication needs no credentials", () => {
  const parsed = mcpFormSchema.safeParse(input)
  assert.ok(parsed.success)
  assert.equal(parseMcpForm(parsed.data).authMode, "none")
})

test("a bearer MCP connection still requires its token", () => {
  assert.equal(mcpFormSchema.safeParse({ ...input, auth_mode: "bearer" }).success, false)
})
