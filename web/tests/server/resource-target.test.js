import { beforeEach, expect, mock, test } from "bun:test"
import { workspacePlacements } from "@/lib/resource-target"

const factory = { id: "aa8d77a1-a4dd-4bf8-a205-abc47884d153", name: "Factory" }
const outdated = { name: "Skills", label: "skills", state: "incompatible", guidance: "Upgrade it." }
const organization = { id: "org", slug: "acme" }
let remembered = []

const query = {
  from: () => query,
  leftJoin: () => query,
  where: () => query,
  orderBy: async () => [factory],
  limit: async () => remembered,
}
const listUnavailableClusterFeatures = mock()
mock.module("server-only", () => ({}))
mock.module("next/headers", () => ({ headers: async () => new Headers({ purpose: "prefetch" }) }))
mock.module("next/server", () => ({ after() {} }))
mock.module("@/db", () => ({
  getDB: () => ({ select: () => query }),
  schema: { installations: {}, lastAccessibleContexts: {} },
}))
mock.module("@/lib/auth", () => ({
  getAuthSession: async () => ({ session: { user: { id: "user" } } }),
}))
mock.module("@/data/gateway", () => ({ serverCall: (_, org) => ({ org }) }))
mock.module("@/lib/gateway/client", () => ({ listUnavailableClusterFeatures }))

const { resolveResourceTarget } = await import("@/data/resource-target")

beforeEach(() => {
  remembered = []
  listUnavailableClusterFeatures.mockReset()
  listUnavailableClusterFeatures.mockResolvedValue({ data: [outdated] })
})

test("Hosted never asks about a cluster", async () => {
  for (const requested of [undefined, "hosted"]) {
    const target = await resolveResourceTarget(organization, requested)
    expect(target).toEqual({ clusters: [factory], cluster: undefined, unavailable: [] })
  }
  expect(listUnavailableClusterFeatures).not.toHaveBeenCalled()
})

test("a chosen or remembered cluster carries only what it cannot serve", async () => {
  const expected = { clusters: [factory], cluster: factory, unavailable: [outdated] }
  expect(await resolveResourceTarget(organization, factory.id)).toEqual(expected)
  remembered = [{ id: factory.id }]
  expect(await resolveResourceTarget(organization, undefined)).toEqual(expected)
  expect(listUnavailableClusterFeatures.mock.calls).toEqual(
    Array(2).fill([{ org: organization.id, path: { clusterId: factory.id } }])
  )
})

test("an unanswered lookup disables nothing", async () => {
  for (const answer of [{ error: { code: "internal_error" } }]) {
    listUnavailableClusterFeatures.mockResolvedValue(answer)
    expect((await resolveResourceTarget(organization, factory.id)).unavailable).toEqual([])
  }
})

test("new workspaces exclude removals while retaining live placement guidance", () => {
  const ready = { ...factory, placement_enabled: true, availability: { state: "available" } }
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
    { id: factory.id, selectable: true },
    { id: "full", selectable: true, message: "At capacity" },
    { id: "offline", selectable: false, message: "Offline" },
    { id: "drained", selectable: false, message: "New workspaces are disabled on this cluster." },
  ])
})
