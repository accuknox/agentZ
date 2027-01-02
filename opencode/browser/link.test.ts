import assert from "node:assert/strict"
import { test } from "node:test"
import { Link } from "./link"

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
