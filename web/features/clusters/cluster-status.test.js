import { expect, test } from "bun:test"
import { clusterStatus } from "@/components/status"

const message = "Shown as is."
const unavailable = (code) => ({ state: "unavailable", code, message })

test.each([
  [undefined, unavailable("not_joined"), "Setup incomplete", undefined],
  ["pending", unavailable("not_joined"), "Waiting for worker", undefined],
  ["disconnected", unavailable("not_joined"), "Setup incomplete", undefined],
  ["pending", unavailable("disconnected"), "Waiting for worker", undefined],
  ["disconnected", unavailable("disconnected"), "Disconnected", message],
  ["active", unavailable("offline"), "Offline", message],
  ["active", { state: "full", code: "agents", message }, "Full", message],
  ["active", { state: "available" }, "Available", undefined],
])("a %s enrollment with %o is %s", (state, availability, label, shown) => {
  const status = clusterStatus({ availability, enrollment: state && { state } })
  expect(status.label).toBe(label)
  expect(status.message).toBe(shown)
})

test.each([
  ["pending", "Deleting"],
  ["deleted", "Deleted"],
  ["abandoned", "Abandoned"],
])("a %s removal hides the connection state", (state, label) => {
  const availability = unavailable("removed")
  expect(
    clusterStatus({ availability, enrollment: { state: "active" }, removal: { state } }).label
  ).toBe(label)
})
