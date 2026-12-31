import assert from "node:assert/strict"
import { test } from "node:test"
import { calculateJwkThumbprint, compactDecrypt, exportJWK, generateKeyPair } from "jose"
import { sealCredential } from "@/features/credentials/seal"
import { providerSubmission } from "./provider-encryption"
import { providerSchema } from "./provider-schema"

test("prepare a private provider without exposing the credential or changing its destination", async () => {
  const marker = "synthetic-private-provider-key"
  const values = providerSchema().parse({
    catalog_provider: "custom",
    kind: "OpenAICompatible",
    display_name: "Private",
    openai_compatible: {
      base_url: "http://model.lab.svc.cluster.local:8080",
      allow_private_endpoint: true,
      auth_mode: "APIKey",
      auth_header: "authorization",
      auth_prefix: "Bearer ",
      headers: [{ name: "x-routing", value: "blue" }],
    },
    models: [],
    credentials: { api_key: marker },
  })
  if (values.kind !== "OpenAICompatible") throw new Error("unexpected provider")
  const installation = crypto.randomUUID()
  const { expected, ...input } = providerSubmission(values)
  const submission = { ...input, expected: { ...expected, installationId: installation } }
  assert.ok(!JSON.stringify(submission.settings).includes(marker))
  assert.deepEqual(submission.settings.credentials, {})
  const { publicKey, privateKey } = await generateKeyPair("RSA-OAEP-256", { modulusLength: 3072 })
  const { kty, n, e } = await exportJWK(publicKey)
  if (!n || !e || !kty) throw new Error("missing public key")
  const fingerprint = await calculateJwkThumbprint(publicKey)
  const id = crypto.randomUUID()
  const encryption_key = { kty, n, e, alg: "RSA-OAEP-256", use: "enc", kid: fingerprint }
  function prepare(host: string) {
    return {
      id,
      cluster_name: "Lab",
      fingerprint,
      encryption_key,
      descriptor: btoa(
        JSON.stringify({
          kind: "inference_provider",
          installation,
          purpose: "create",
          operation: id,
          key_id: fingerprint,
          configuration: {
            name: "ip-test",
            generation: 1,
            spec: {
              kind: "OpenAICompatible",
              catalogProvider: "custom",
              displayName: "Private",
              createdByUserID: "",
              lastModifiedByUserID: "",
              models: [],
              openAICompatible: {
                baseURL: host,
                authMode: "APIKey",
                allowPrivateEndpoint: true,
                authHeader: "authorization",
                authPrefix: "Bearer ",
                headers: [{ name: "x-routing", value: "blue" }],
              },
            },
          },
        })
      ),
    }
  }
  const envelope = await sealCredential({
    ...submission,
    prepared: prepare(values.openai_compatible.base_url),
  })
  assert.ok(!envelope.includes(marker))
  const { plaintext } = await compactDecrypt(envelope, privateKey)
  assert.deepEqual(JSON.parse(new TextDecoder().decode(plaintext)).credential, { api_key: marker })
  await assert.rejects(
    sealCredential({ ...submission, prepared: prepare("https://other.invalid") }),
    /authorized settings differ/
  )
})
