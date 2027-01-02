import assert from "node:assert/strict"
import { test } from "node:test"
import {
  calculateJwkThumbprint,
  compactDecrypt,
  exportJWK,
  generateKeyPair,
  type CryptoKey,
  type JWK,
} from "jose"
import type { PreparedCredential } from "@/lib/gateway/client"
import { sealCredential, SealError, type ExpectedCredential } from "./seal"

const marker = "synthetic-marker-5d10"
const id = "0193f0a0-0000-7000-8000-000000000001"
const installation = "0193f0a0-0000-7000-8000-0000000000aa"
const expected: ExpectedCredential = {
  installationId: installation,
  configuration: { agent: "researcher", hosts: ["api.example.com"], key: "API_KEY" },
  kind: "agent_secret",
  purpose: "create",
  workspaceId: "ws-1",
}

async function recipient(): Promise<{ jwk: JWK; fingerprint: string; privateKey: CryptoKey }> {
  const { privateKey, publicKey } = await generateKeyPair("RSA-OAEP-256", { modulusLength: 3072 })
  const { e, kty, n } = await exportJWK(publicKey)
  const fingerprint = await calculateJwkThumbprint({ e, kty, n } as JWK)
  return {
    fingerprint,
    jwk: { alg: "RSA-OAEP-256", e, kid: fingerprint, kty, n, use: "enc" } as JWK,
    privateKey,
  }
}

const key = await recipient()

function prepare(change: Record<string, unknown> = {}, encryptionKey: JWK = key.jwk) {
  const descriptor = JSON.stringify({
    configuration: { ...expected.configuration, agent_uid: "uid-1" },
    installation,
    key_id: key.fingerprint,
    kind: "agent_secret",
    operation: id,
    purpose: "create",
    workspace: "ws-1",
    ...change,
  })
  return {
    cluster_name: "East",
    descriptor: btoa(descriptor),
    encryption_key: encryptionKey as PreparedCredential["encryption_key"],
    fingerprint: key.fingerprint,
    id,
  }
}

test("only the cluster can read a sealed credential", async () => {
  const prepared = prepare()
  const credential = { value: `${marker} ünïcode` }
  const envelope = await sealCredential({ credential, expected, prepared })
  assert.equal(envelope.split(".").length, 5)
  const { plaintext, protectedHeader } = await compactDecrypt(envelope, key.privateKey)
  assert.deepEqual(JSON.parse(new TextDecoder().decode(plaintext)), {
    credential,
    descriptor: prepared.descriptor,
  })
  assert.deepEqual(protectedHeader, {
    alg: "RSA-OAEP-256",
    enc: "A256GCM",
    kid: key.fingerprint,
    typ: "agentz-credential-v1+jwe",
  })
})

const attacker = await recipient()
const refused: Record<string, PreparedCredential> = {
  "another cluster's key": prepare({}, attacker.jwk),
  "a key that lies about its ID": prepare({}, { ...attacker.jwk, kid: key.fingerprint }),
  "a private key": prepare({}, { ...key.jwk, d: "AQAB" }),
  "a weak algorithm": prepare({}, { ...key.jwk, alg: "RSA-OAEP" }),
  "a changed host": prepare({
    configuration: { ...expected.configuration, hosts: ["attacker.example.com"] },
  }),
  "an extra host": prepare({
    configuration: { ...expected.configuration, hosts: ["api.example.com", "b.example.com"] },
  }),
  "another cluster": prepare({ installation: "0193f0a0-0000-7000-8000-0000000000bb" }),
  "another workspace": prepare({ workspace: "ws-2" }),
  "a replacement instead of a new secret": prepare({ purpose: "replace" }),
  "another resource kind": prepare({ kind: "mcp_connection" }),
  "another request": prepare({ operation: "0193f0a0-0000-7000-8000-000000000002" }),
  "an unreadable descriptor": { ...prepare(), descriptor: "%%%" },
}
for (const [name, prepared] of Object.entries(refused)) {
  test(`refuses ${name}`, async () => {
    await assert.rejects(
      sealCredential({ credential: { value: marker }, expected, prepared }),
      (error) => error instanceof SealError && !error.message.includes(marker)
    )
  })
}

test("refuses a credential the gateway would reject for its size", async () => {
  const oversized = { value: "x".repeat(1024 * 1024) }
  await assert.rejects(
    sealCredential({ credential: oversized, expected, prepared: prepare() }),
    /too large/
  )
})

const signIn = { token_endpoint: "https://login.example.com/token" }

test("refuses a client secret for a different token endpoint", async () => {
  const configuration = { ...expected.configuration, oauth: { ...signIn, resource: "found" } }
  const input = { credential: { client_secret: marker }, prepared: prepare({ configuration }) }
  const sealed = await sealCredential({ ...input, expected: { ...expected, oauth: signIn } })
  assert.ok(sealed.length > 0)
  const changed = { token_endpoint: "https://attacker.example.com/token" }
  await assert.rejects(
    sealCredential({ ...input, expected: { ...expected, oauth: changed } }),
    /authorized settings differ/
  )
})
