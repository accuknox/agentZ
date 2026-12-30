import assert from "node:assert/strict"
import { test } from "node:test"
import type {
  InferenceProviderKind,
  InferenceProviderWriteDiscriminatorWritable,
} from "@/lib/gateway/client"
import { providerDefaults, providerSchema } from "./provider-schema"

function draft(provider_kind: InferenceProviderKind): InferenceProviderWriteDiscriminatorWritable {
  const provider = providerDefaults(
    { provider_kind, provider_id: "catalog", name: "Provider", base_url: "https://example.com" },
    "Example"
  )
  return {
    ...provider,
    models: [
      {
        id: "gpt",
        display_name: "GPT",
        capabilities: { attachment: false, reasoning: false, temperature: true, tool_call: true },
        modalities: { input: ["text"], output: ["text"] },
        limits: { context: 128000, output: 16384 },
      },
    ],
  }
}

test("subscription providers discard credential fields and select the correct catalog", () => {
  for (const [kind, catalog] of [
    ["OpenAICodex", "openai"],
    ["ClaudeSubscription", "anthropic"],
  ] as const) {
    const data = providerSchema().parse({ ...draft(kind), credentials: { api_key: "stale" } })
    assert.equal(data.catalog_provider, catalog)
    assert.ok(!("credentials" in data))
  }
})
test("Bedrock edits allow saved credentials, require complete replacements and reject a switch without a token", () => {
  const value = draft("Bedrock")
  const edit = providerSchema(value)
  assert.equal(providerSchema().safeParse(value).success, false)
  assert.ok(edit.safeParse(value).success)
  assert.equal(edit.safeParse({ ...value, credentials: { access_key: "new" } }).success, false)
  const bearer = { ...value, bedrock: { region: "us-east-1", auth_mode: "BearerToken" } }
  assert.equal(edit.safeParse(bearer).success, false)
  assert.ok(edit.safeParse({ ...bearer, credentials: { bearer_token: "new" } }).success)
})
test("Azure Foundry requires a project and all three service principal fields", () => {
  const azure = {
    resource_type: "Foundry",
    resource_name: "demo",
    auth_mode: "ServicePrincipal",
    api_version: "v1",
    project: "example",
  }
  const data = {
    ...draft("Azure"),
    azure,
    credentials: { client_id: "id", client_secret: "secret", tenant_id: "tenant" },
  }
  assert.ok(providerSchema().safeParse(data).success)
  assert.equal(
    providerSchema().safeParse({ ...data, azure: { ...azure, project: undefined } }).success,
    false
  )
  assert.equal(
    providerSchema().safeParse({ ...data, credentials: { client_id: "id" } }).success,
    false
  )
})
test("compatible providers default to verified TLS, deny private endpoints and reject reserved static headers", () => {
  const data = { ...draft("OpenAICompatible"), credentials: { api_key: "key" } }
  const parsed = providerSchema().parse(data)
  assert.ok(parsed.kind === "OpenAICompatible")
  assert.equal(parsed.openai_compatible.skip_tls_verify, false)
  assert.equal(parsed.openai_compatible.allow_private_endpoint, false)
  const http = providerSchema().parse({
    ...data,
    openai_compatible: {
      ...parsed.openai_compatible,
      base_url: "http://203.0.113.8/v1",
      skip_tls_verify: true,
    },
  })
  assert.ok(http.kind === "OpenAICompatible")
  assert.equal(http.openai_compatible.skip_tls_verify, false)
  for (const name of ["authorization", "x-api-key", "host", "cookie"]) {
    assert.equal(
      providerSchema().safeParse({
        ...data,
        openai_compatible: { ...parsed.openai_compatible, headers: [{ name, value: "unsafe" }] },
      }).success,
      false
    )
  }
})
