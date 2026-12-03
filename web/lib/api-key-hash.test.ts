import assert from "node:assert/strict"
import { test } from "node:test"
import { hashAPIKey } from "./api-key-hash"

process.env.DATABASE_URL = "postgres://localhost:5432/agentz"
process.env.BETTER_AUTH_URL = "http://localhost:3000"
process.env.BETTER_AUTH_SECRET = "test-better-auth-secret-0123456789abcdef"
process.env.MCP_OAUTH_COOKIE_SECRET = "test-mcp-oauth-secret-0123456789abcdef"
process.env.AGENTZ_API_KEY_PEPPER = "test-pepper-0123456789abcdef0123456789"
process.env.ENABLE_EMAIL_PASSWORD_AUTH = "true"
process.env.ORGANIZATION_ASSETS_S3_REGION = "us-east-1"
process.env.ORGANIZATION_ASSETS_S3_BUCKET = "agentz-assets"
process.env.ORGANIZATION_ASSETS_PUBLIC_BASE_URL = "http://localhost:9000"

// Must match internal/gateway TestHashAPIKey: HMAC-SHA256 of the pepper over
// the raw secret, base64url encoded without padding.
test("hashAPIKey matches the gateway peppered digest", () => {
  assert.equal(
    hashAPIKey("opk_abc123secret"),
    "KgIqGZubhbwwDDwEPAsAFDEsH9qjMx2CppF7tEef_xA"
  )
})

test("hashAPIKey is deterministic and secret-dependent", () => {
  assert.equal(hashAPIKey("opk_abc123secret"), hashAPIKey("opk_abc123secret"))
  assert.notEqual(hashAPIKey("opk_abc123secret"), hashAPIKey("whk_other999"))
})
