import assert from "node:assert/strict"
import { test } from "node:test"
import { Link } from "./link"

/** Sends frames as fast as the link allows over a simulated connection. */
function simulate({
  rtt,
  rate,
  bytes,
  ms,
}: {
  rtt: number
  rate: number
  bytes: number
  ms: number
}) {
  const link = new Link()
  link.measure(rtt)
  const acks: number[] = []
  const delays: number[] = []
  let free = 0
  let sent = 0
  for (let now = 0; now < ms; now++) {
    while (acks.length && acks[0] <= now) link.acknowledge(acks.shift() ?? 0)
    if (now % 25 || link.delay(now) > 0) continue
    free = Math.max(free, now) + bytes / rate
    link.send(bytes, now)
    acks.push(free + rtt)
    if (now > ms / 2) {
      sent++
      delays.push(free - now)
    }
  }
  return { fps: (sent * 2000) / ms, latency: Math.max(...delays) }
}

test("distance does not lower the frame rate", () => {
  for (const rtt of [1, 40, 150, 300])
    assert.ok(simulate({ rtt, rate: 12_500, bytes: 200_000, ms: 6000 }).fps >= 38, `${rtt} ms`)
})

test("a slow connection skips frames instead of falling behind", () => {
  const { fps, latency } = simulate({ rtt: 80, rate: 1250, bytes: 100_000, ms: 6000 })
  assert.ok(fps > 8 && fps < 13, `${fps} fps`)
  assert.ok(latency < 150, `${latency} ms behind`)
})

test("a viewer that stops answering gets nothing more until it does", () => {
  const link = new Link()
  link.measure(40)
  link.send(1000, 0)
  assert.equal(link.delay(10), Infinity)
  link.acknowledge(50)
  assert.equal(link.delay(50), 0)
  link.send(1000, 60)
  assert.equal(link.delay(5000), Infinity)
  link.acknowledge(5001)
  assert.equal(link.delay(5001), 0)
})
