import assert from "node:assert/strict"
import { test } from "node:test"

import { createGatewayFetch } from "./index"

function connectionRefusedError() {
  return Object.assign(new TypeError("Unable to connect"), { code: "ECONNREFUSED" })
}

function connectionResetError() {
  return Object.assign(new TypeError("Connection reset"), { code: "ECONNRESET" })
}

test("retries PATCH requests with JSON bodies across ECONNREFUSED and 503", async () => {
  const bodies: string[] = []
  let attempts = 0
  let clock = 0
  const delays: number[] = []

  const retryingFetch = createGatewayFetch(
    (async (input: RequestInfo | URL) => {
      attempts += 1
      assert.ok(input instanceof Request)
      bodies.push(await input.text())
      if (attempts <= 2) {
        throw connectionRefusedError()
      }
      if (attempts === 3) {
        return new Response("unavailable", { status: 503 })
      }
      return new Response(JSON.stringify({ ok: true }), { status: 200 })
    }) as typeof fetch,
    {
      budgetMs: 5_000,
      initialDelayMs: 100,
      maxDelayMs: 500,
      now: () => clock,
      sleep: async (ms) => {
        delays.push(ms)
        clock += ms
      },
    }
  )

  const request = new Request("http://gateway.test/api/status", {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ phase: "Running", message: "starting" }),
  })
  const response = await retryingFetch(request)

  assert.equal(response.status, 200)
  assert.equal(attempts, 4)
  assert.deepEqual(delays, [100, 200, 400])
  assert.deepEqual(bodies, Array(4).fill(JSON.stringify({ phase: "Running", message: "starting" })))
})

test("retries POST on ECONNREFUSED but does not retry POST on ECONNRESET or 503", async () => {
  let clock = 0
  let refusedAttempts = 0
  const retryPreConnect = createGatewayFetch(
    (async () => {
      refusedAttempts += 1
      if (refusedAttempts === 1) {
        throw connectionRefusedError()
      }
      return new Response("created", { status: 201 })
    }) as typeof fetch,
    {
      budgetMs: 1_000,
      initialDelayMs: 50,
      now: () => clock,
      sleep: async (ms) => {
        clock += ms
      },
    }
  )

  const created = await retryPreConnect(
    new Request("http://gateway.test/api/runs", { method: "POST", body: "{}" })
  )
  assert.equal(created.status, 201)
  assert.equal(refusedAttempts, 2)

  let resetAttempts = 0
  const noRetryReset = createGatewayFetch(
    (async () => {
      resetAttempts += 1
      throw connectionResetError()
    }) as typeof fetch,
    { budgetMs: 1_000, initialDelayMs: 50 }
  )
  await assert.rejects(
    noRetryReset(new Request("http://gateway.test/api/runs", { method: "POST", body: "{}" })),
    { code: "ECONNRESET" }
  )
  assert.equal(resetAttempts, 1)

  let unavailableAttempts = 0
  const noRetry503 = createGatewayFetch(
    (async () => {
      unavailableAttempts += 1
      return new Response("unavailable", { status: 503 })
    }) as typeof fetch,
    { budgetMs: 1_000, initialDelayMs: 50 }
  )
  const unavailable = await noRetry503(
    new Request("http://gateway.test/api/runs", { method: "POST", body: "{}" })
  )
  assert.equal(unavailable.status, 503)
  assert.equal(unavailableAttempts, 1)
})

test("does not retry client 4xx errors or aborted requests", async () => {
  let statusAttempts = 0
  const noRetry409 = createGatewayFetch(
    (async () => {
      statusAttempts += 1
      return new Response("conflict", { status: 409 })
    }) as typeof fetch,
    { budgetMs: 1_000, initialDelayMs: 50 }
  )
  const conflict = await noRetry409(
    new Request("http://gateway.test/api/status", { method: "PATCH", body: "{}" })
  )
  assert.equal(conflict.status, 409)
  assert.equal(statusAttempts, 1)

  const controller = new AbortController()
  let abortAttempts = 0
  const abortedFetch = createGatewayFetch(
    (async () => {
      abortAttempts += 1
      controller.abort(new Error("canceled"))
      throw connectionRefusedError()
    }) as typeof fetch,
    { budgetMs: 1_000, initialDelayMs: 50 }
  )
  await assert.rejects(
    abortedFetch(
      new Request("http://gateway.test/api/status", {
        method: "PATCH",
        body: "{}",
        signal: controller.signal,
      })
    )
  )
  assert.equal(abortAttempts, 1)
})
