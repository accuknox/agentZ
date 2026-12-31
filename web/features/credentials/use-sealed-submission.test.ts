import assert from "node:assert/strict"
import { test } from "node:test"
import { calculateJwkThumbprint, exportJWK, generateKeyPair, type JWK } from "jose"
import type { Credential, PreparedCredential } from "@/lib/gateway/client"
import { gatewayErrorInterceptor } from "@/lib/gateway/errors"
import type { ExpectedCredential } from "./seal"
import { createSealedSubmission, type SealedActions } from "./use-sealed-submission"

const marker = "synthetic-marker-e41b"
const settings = { key: "API_KEY" }
const expected: ExpectedCredential = {
  configuration: settings,
  installationId: "0193f0a0-0000-7000-8000-0000000000aa",
  kind: "agent_secret",
  purpose: "create",
}

const { publicKey } = await generateKeyPair("RSA-OAEP-256", { modulusLength: 3072 })
const { e, kty, n } = await exportJWK(publicKey)
const fingerprint = await calculateJwkThumbprint({ e, kty, n } as JWK)

/** A gateway that records what it receives and answers each submission in turn. */
function gateway(answers: ("lost" | "saved" | "conflict" | "internal_error")[]) {
  const prepared: string[] = []
  const submitted: { id: string; envelope: string }[] = []
  const actions: SealedActions<typeof settings> = {
    prepare: async (id, received) => {
      prepared.push(JSON.stringify([id, received]))
      const { installationId, ...authorized } = expected
      const descriptor = {
        ...authorized,
        installation: installationId,
        key_id: fingerprint,
        operation: id,
      }
      return {
        prepared: {
          cluster_name: "East",
          descriptor: btoa(JSON.stringify(descriptor)),
          encryption_key: { alg: "RSA-OAEP-256", e, kid: fingerprint, kty, n, use: "enc" },
          fingerprint,
          id,
        } as PreparedCredential,
      }
    },
    submit: async (id, envelope) => {
      submitted.push({ id, envelope })
      const answer = answers.shift()
      if (answer === "lost") throw new Error("network error")
      if (answer === "saved") return { credential: { id, state: "queued" } as Credential }
      return { error: { code: answer ?? "conflict", message: "Failed" } }
    },
  }
  return { actions, prepared, submitted }
}

test("saving again after a lost response repeats the same encrypted request", async () => {
  const { actions, prepared, submitted } = gateway(["lost", "internal_error", "saved"])
  const save = createSealedSubmission<typeof settings>()
  const input = { credential: { value: marker }, expected, settings }

  assert.equal((await save(actions, input)).error?.code, "response_lost")
  assert.equal((await save(actions, input)).error?.code, "internal_error")
  assert.equal((await save(actions, input)).error, undefined)
  assert.equal(prepared.length, 1)
  assert.equal(submitted.length, 3)
  assert.equal(new Set(submitted.map((request) => JSON.stringify(request))).size, 1)
  assert.ok(!JSON.stringify([prepared, submitted]).includes(marker))
})

const unknownOutcomes = [
  ["a lost reply", gatewayErrorInterceptor(new TypeError("Failed to fetch"))],
  [
    "a proxy error page",
    gatewayErrorInterceptor("<html>Bad gateway</html>", new Response(null, { status: 502 })),
  ],
] as const

for (const [name, error] of unknownOutcomes) {
  test(`saving again after ${name} to prepare resumes the same request`, async () => {
    const { actions, prepared, submitted } = gateway(["saved"])
    const save = createSealedSubmission<typeof settings>()
    const input = { credential: { value: marker }, expected, settings }
    const unanswered: typeof actions = {
      ...actions,
      prepare: async (id, received) => {
        await actions.prepare(id, received)
        return { error }
      },
    }

    assert.deepEqual(await save(unanswered, input), { error })
    assert.equal(submitted.length, 0)
    assert.equal((await save(actions, input)).error, undefined)
    assert.equal(prepared.length, 2)
    assert.equal(prepared[0], prepared[1])
    assert.equal(submitted.length, 1)
  })

  test(`saving again after ${name} to submit repeats the same encrypted request`, async () => {
    const { actions, prepared, submitted } = gateway(["saved", "saved"])
    const save = createSealedSubmission<typeof settings>()
    const input = { credential: { value: marker }, expected, settings }
    const unanswered: typeof actions = {
      ...actions,
      submit: async (id, envelope) => {
        await actions.submit(id, envelope)
        return { error }
      },
    }

    assert.deepEqual(await save(unanswered, input), { error })
    assert.equal((await save(actions, input)).error, undefined)
    assert.equal(prepared.length, 1)
    assert.equal(submitted.length, 2)
    assert.deepEqual(submitted[0], submitted[1])
    assert.ok(!JSON.stringify([prepared, submitted]).includes(marker))
  })
}

test("a changed value or a refused request starts a new attempt", async () => {
  const { actions, submitted } = gateway(["lost", "conflict", "saved"])
  const save = createSealedSubmission<typeof settings>()

  await save(actions, { credential: { value: "first" }, expected, settings })
  await save(actions, { credential: { value: "second" }, expected, settings })
  await save(actions, { credential: { value: "second" }, expected, settings })
  assert.equal(new Set(submitted.map(({ id }) => id)).size, 3)
})

test("nothing is submitted when the authorized settings differ from the form", async () => {
  const { actions, submitted } = gateway(["saved"])
  const save = createSealedSubmission<typeof settings>()
  const result = await save(actions, {
    credential: { value: marker },
    expected: { ...expected, configuration: { key: "OTHER" } },
    settings,
  })
  assert.equal(result.error?.code, "encryption_failed")
  assert.equal(submitted.length, 0)
})
