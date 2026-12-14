import assert from "node:assert/strict"
import { test } from "node:test"

import { createGatewayFetch } from "../lib/gateway"
import { enqueueStatusWrite } from "./set_workflowrun_status"

test("serializes overlapping status writes across gateway ECONNREFUSED retries", async () => {
  const delivered: string[] = []
  let clock = 0
  let gatewayReady = false
  let refusedCount = 0

  const retryingFetch = createGatewayFetch(
    (async (input: RequestInfo | URL) => {
      assert.ok(input instanceof Request)
      const body = JSON.parse(await input.text()) as { label: string }
      if (!gatewayReady) {
        refusedCount += 1
        if (refusedCount >= 2) {
          gatewayReady = true
        }
        throw Object.assign(new TypeError("Unable to connect"), { code: "ECONNREFUSED" })
      }
      delivered.push(body.label)
      return new Response(null, { status: 204 })
    }) as typeof fetch,
    {
      budgetMs: 5_000,
      initialDelayMs: 100,
      maxDelayMs: 400,
      now: () => clock,
      sleep: async (ms) => {
        clock += ms
        await Promise.resolve()
      },
    }
  )

  const send = (label: string) =>
    enqueueStatusWrite("ses_1", undefined, async () => {
      const response = await retryingFetch(
        new Request("http://gateway.test/status", {
          method: "PATCH",
          body: JSON.stringify({ label }),
        })
      )
      assert.equal(response.status, 204)
      return label
    })

  const results = await Promise.all([
    send("node:verify:Running"),
    send("node:verify:Succeeded"),
    send("run:Succeeded"),
  ])

  assert.deepEqual(results, ["node:verify:Running", "node:verify:Succeeded", "run:Succeeded"])
  assert.deepEqual(delivered, ["node:verify:Running", "node:verify:Succeeded", "run:Succeeded"])
})

test("advances the queue after an error or aborted waiter without reordering", async () => {
  const order: string[] = []
  let releaseFirst!: () => void
  const firstGate = new Promise<void>((resolve) => {
    releaseFirst = resolve
  })

  const first = enqueueStatusWrite("ses_2", undefined, async () => {
    order.push("first:start")
    await firstGate
    order.push("first:fail")
    throw new Error("boom")
  })

  const controller = new AbortController()
  const aborted = enqueueStatusWrite("ses_2", controller.signal, async () => {
    order.push("aborted:should-not-run")
  })
  const third = enqueueStatusWrite("ses_2", undefined, async () => {
    order.push("third:run")
    return "ok"
  })

  controller.abort(new Error("canceled"))
  await assert.rejects(aborted, /canceled/)

  releaseFirst()
  await assert.rejects(first, /boom/)
  assert.equal(await third, "ok")
  assert.deepEqual(order, ["first:start", "first:fail", "third:run"])
})
