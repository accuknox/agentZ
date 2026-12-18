import assert from "node:assert/strict"
import { test } from "node:test"
import { NextRequest } from "next/server"
import { proxy } from "./proxy"

test("proxy answers API requests without a session cookie with 401", async () => {
  const response = proxy(new NextRequest("http://localhost/api/gateway/token"))
  assert.equal(response.status, 401)
  assert.deepEqual(await response.json(), { message: "Unauthorized" })
})

test("proxy redirects page requests without a session cookie to sign-in", () => {
  const response = proxy(new NextRequest("http://localhost/orgs/acme"))
  assert.equal(response.status, 307)
  assert.match(response.headers.get("location") ?? "", /\/signin/)
})

test("only the OpenCode host permits pairing requests without a session", () => {
  const previous = process.env.OPENCODE_BASE_URL
  try {
    process.env.OPENCODE_BASE_URL = "https://opencode.test"
    const scan = (host: string) =>
      proxy(new NextRequest("http://web:3000/auth/connect/code", { headers: { host } }))
    assert.equal(scan("opencode.test").headers.get("x-middleware-next"), "1")
    assert.equal(scan("OpenCode.test:443").headers.get("x-middleware-next"), "1")
    assert.equal(scan("opencode.test:8443").status, 404)
    assert.equal(scan("opencode.test:invalid").status, 404)
    assert.equal(scan("web.test@opencode.test").status, 404)
    assert.equal(scan("web.test").status, 404)
    assert.equal(proxy(new NextRequest("https://opencode.test/auth/connection")).status, 307)
    process.env.OPENCODE_BASE_URL = "https://opencode.test:8443"
    assert.equal(scan("opencode.test:8443").headers.get("x-middleware-next"), "1")
    assert.equal(scan("opencode.test").status, 404)
    assert.equal(scan("opencode.test:443").status, 404)
    process.env.OPENCODE_BASE_URL = "http://opencode.test"
    assert.equal(scan("opencode.test:80").headers.get("x-middleware-next"), "1")
    assert.equal(scan("opencode.test:443").status, 404)
    delete process.env.OPENCODE_BASE_URL
    assert.equal(scan("opencode.test").status, 404)
  } finally {
    if (previous === undefined) delete process.env.OPENCODE_BASE_URL
    else process.env.OPENCODE_BASE_URL = previous
  }
})
