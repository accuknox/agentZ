import { expect, test } from "bun:test"
import { workspacePlacements } from "@/lib/resource-target"

test("new workspaces exclude removals while retaining live placement guidance", () => {
  const ready = { id: "ready", placement_enabled: true, availability: { state: "available" } }
  const full = { ...ready, id: "full", availability: { state: "full", message: "At capacity" } }
  const offline = {
    ...ready,
    id: "offline",
    availability: { state: "unavailable", message: "Offline" },
  }
  const drained = { ...ready, id: "drained", placement_enabled: false }
  const retired = ["pending", "abandoned", "deleted"].map((state) => ({
    ...ready,
    id: state,
    removal: { state },
  }))
  expect(workspacePlacements([offline, drained, ...retired])).toEqual([])
  expect(workspacePlacements([ready, full, offline, drained, ...retired])).toMatchObject([
    { id: "ready", selectable: true },
    { id: "full", selectable: true, message: "At capacity" },
    { id: "offline", selectable: false, message: "Offline" },
    { id: "drained", selectable: false, message: "New workspaces are disabled on this cluster." },
  ])
})
