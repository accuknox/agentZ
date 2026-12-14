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
