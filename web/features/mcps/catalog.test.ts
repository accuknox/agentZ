import assert from "node:assert/strict"
import { describe, test } from "node:test"
import { zMcpConnectionName } from "@/lib/gateway/client/zod.gen"
import { defaultMcpConnectionName, mcpServers } from "./catalog"

describe("defaultMcpConnectionName", () => {
  test("slugifies provider names into valid MCP connection names", () => {
    assert.equal(defaultMcpConnectionName("GitHub"), "github")
    assert.equal(defaultMcpConnectionName("Adobe Experience Manager"), "adobe-experience-manager")
    assert.equal(defaultMcpConnectionName("Apollo.io"), "apollo-io")
    assert.equal(defaultMcpConnectionName("  Linear  "), "linear")
  })

  test("truncates names longer than 32 characters without a trailing hyphen", () => {
    const longName = "Very Long Enterprise Integration Service Name"
    const slug = defaultMcpConnectionName(longName)
    assert.ok(slug.length <= 32)
    assert.equal(slug.endsWith("-"), false)
    assert.equal(zMcpConnectionName.safeParse(slug).success, true)
  })

  test("produces a valid zMcpConnectionName for every catalog server", () => {
    for (const server of mcpServers) {
      const slug = defaultMcpConnectionName(server.name)
      assert.equal(zMcpConnectionName.safeParse(slug).success, true, `${server.name} -> ${slug}`)
    }
  })
})
