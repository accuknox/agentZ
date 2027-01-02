import assert from "node:assert/strict"
import { describe, test } from "node:test"
import {
  encodeSelectionHistory,
  readSelectionHistory,
  rememberSelection,
  invalidateSelections,
  routeFallback,
  restoreSelection,
  selectionCookie,
  selectionURL,
  type SelectionHistory,
} from "./page-selection"

const scope = JSON.stringify(["user", "organization", "workspace"])
const history: SelectionHistory = [
  [scope, "lens/traces", { agent_name: "b", session_id: "b-two" }],
  [scope, "lens/traces", { agent_name: "a", session_id: "a-two" }],
  [scope, "lens/mcp", { agent_name: "b", session_id: "b-mcp" }],
  [scope, "lens/mcp", { agent_name: "a", session_id: "a-mcp" }],
]

describe("selection restoration", () => {
  test("keeps pages, accounts, workspaces and parent histories independent", () => {
    assert.deepEqual(restoreSelection(history, scope, "lens/traces", {}), {
      agent_name: "b",
      app_client_id: undefined,
      user_id: undefined,
      session_id: "b-two",
    })
    assert.deepEqual(restoreSelection(history, scope, "lens/traces", { agent_name: "a" }), {
      agent_name: "a",
      session_id: "a-two",
    })
    assert.equal(
      restoreSelection(history, "another scope", "lens/traces", {}).agent_name,
      undefined
    )
    assert.equal(restoreSelection(history, scope, "secrets", {}).agent_name, undefined)
    assert.equal(
      restoreSelection(history, scope, "lens/traces", { agent_name: "c" }).session_id,
      undefined
    )
    assert.equal(
      restoreSelection(history, scope, "lens/mcp", { agent_name: "a" }).session_id,
      "a-mcp"
    )
  })

  test("explicit links win, including invalid and explicitly empty values", () => {
    assert.equal(
      restoreSelection(history, scope, "lens/traces", {
        agent_name: "b",
        session_id: "explicit",
      }).session_id,
      "explicit"
    )
    assert.equal(restoreSelection(history, scope, "lens/traces", { agent_name: "" }).agent_name, "")
  })

  test("replaces only the selected parent's child and removes confirmed missing branches", () => {
    const updated = rememberSelection(
      history,
      scope,
      "lens/traces",
      { agent_name: "a", session_id: "a-three" },
      { agent_name: "a", session_id: "a-three" }
    )
    assert.equal(restoreSelection(updated, scope, "lens/traces", {}).session_id, "a-three")
    assert.equal(
      restoreSelection(updated, scope, "lens/traces", { agent_name: "b" }).session_id,
      "b-two"
    )
    const repaired = rememberSelection(
      updated,
      scope,
      "lens/traces",
      { agent_name: "b", session_id: "b-one" },
      { agent_name: "a", session_id: "a-three" }
    )
    assert.equal(
      restoreSelection(repaired, scope, "lens/traces", { agent_name: "a" }).session_id,
      undefined
    )
    assert.equal(restoreSelection(repaired, scope, "lens/mcp", {}).session_id, "b-mcp")
  })

  test("empty options clear the invalid branch without inventing a selection", () => {
    const next = rememberSelection(
      history,
      scope,
      "lens/traces",
      {},
      { agent_name: "b", session_id: "b-two" }
    )
    assert.equal(
      next.some(([, page, value]) => page === "lens/traces" && value.agent_name === "b"),
      false
    )
    assert.equal(
      next.some(([, page, value]) => page === "lens/traces" && value.agent_name === "a"),
      true
    )
  })
})

describe("bounded browser storage", () => {
  test("round trips identifiers and rejects malformed data at the boundary", () => {
    assert.deepEqual(readSelectionHistory(encodeSelectionHistory(history)), history)
    for (const raw of [
      undefined,
      "%",
      "{}",
      "%5B42%5D",
      encodeURIComponent(JSON.stringify([[scope, "unknown", {}]])),
      "x".repeat(4000),
    ]) {
      assert.deepEqual(readSelectionHistory(raw), [])
    }
  })

  test("evicts oldest history using encoded bytes, retaining the newest fitting entry", () => {
    const large: SelectionHistory = Array.from({ length: 100 }, (_, index) => [
      scope,
      "lens/traces",
      { agent_name: `agent-${index}`, session_id: "世界".repeat(15) },
    ])
    const encoded = encodeSelectionHistory(large)
    assert.ok(encoded.length + selectionCookie.length <= 3500)
    const decoded = readSelectionHistory(encoded)
    assert.ok(decoded.length > 0)
    assert.ok(decoded.length < large.length)
    assert.deepEqual(decoded[0], large[0])
    assert.equal(large.length, 100)
  })
})

test("selection URLs remove old descendants and cursors while preserving unrelated filters", () => {
  const search = new URLSearchParams(
    "agent_name=a&session_id=old&page_token=p&token_stack=s&telemetry_page_token=t&telemetry_token_stack=u&from=2026-09-01&sort_by=name"
  )
  const url = selectionURL("/page", search, { agent_name: "b", session_id: "new" }, true)
  assert.equal(url, "/page?from=2026-09-01&sort_by=name&agent_name=b&session_id=new")
  assert.equal(search.get("page_token"), "p")
})

test("selection URLs preserve explicit empty values so a cleared filter can be linked", () => {
  const url = selectionURL(
    "/page",
    new URLSearchParams("agent_name=old&sort_by=name"),
    { agent_name: "" },
    true
  )
  const params = new URL(url, "http://test").searchParams
  assert.equal(params.get("agent_name"), "")
  assert.equal(params.has("app_client_id"), false)
  assert.equal(params.get("sort_by"), "name")

  const saved: SelectionHistory = [
    [scope, "workflows/graphs", { agent_name: "saved", workflow_name: "saved-workflow" }],
  ]
  const restored = restoreSelection(saved, scope, "workflows/graphs", {
    agent_name: params.get("agent_name") ?? undefined,
  })
  assert.equal(restored.agent_name, "")
  assert.equal(restored.workflow_name, undefined)
})

test("Lens sessions stay under their native or external parent on both pages", () => {
  for (const page of ["lens/traces", "lens/mcp"] as const) {
    const choices: SelectionHistory = [
      [scope, page, { agent_name: "native", session_id: "native-session" }],
      [scope, page, { app_client_id: "claude", session_id: "claude-session" }],
      [scope, page, { app_client_id: "codex", session_id: "codex-session" }],
      [scope, page, { app_client_id: "app" }],
    ]
    assert.equal(
      restoreSelection(choices, scope, page, { app_client_id: "claude" }).session_id,
      "claude-session"
    )
    assert.equal(
      restoreSelection(choices, scope, page, { agent_name: "native" }).session_id,
      "native-session"
    )
    assert.equal(
      restoreSelection(choices, scope, page, { app_client_id: "app" }).session_id,
      undefined
    )
  }
})

test("switching Lens sources or sessions clears the previous recording selection", () => {
  const path = "/orgs/org/workspaces/workspace/lens/traces"
  const search = new URLSearchParams({
    app_client_id: "claude",
    session_id: "first-session",
    trace_id: "11111111111111111111111111111111",
    span_id: "1111111111111111",
    operation_id: "42",
    section: "input_messages",
    from: "2026-10-27",
  })
  const next = new URL(
    selectionURL(path, search, { app_client_id: "codex", session_id: "codex-session" }, true),
    "http://test"
  ).searchParams
  assert.equal(next.get("session_id"), "codex-session")
  for (const key of ["trace_id", "span_id", "operation_id", "section"]) {
    assert.equal(next.get(key), null)
  }
  assert.equal(next.get("from"), "2026-10-27")
  const direct = new URL(
    selectionURL(path, search, { app_client_id: "claude", session_id: "first-session" }, false),
    "http://test"
  ).searchParams
  for (const key of ["trace_id", "span_id", "operation_id", "section"]) {
    assert.equal(direct.get(key), search.get(key))
  }
})

test("deletion invalidates related pages and descendants while preserving scopes and parents", () => {
  const saved: SelectionHistory = [
    [scope, "lens/traces", { agent_name: "a", session_id: "gone" }],
    [scope, "lens/mcp", { agent_name: "a", session_id: "gone" }],
    [scope, "lens/traces", { agent_name: "b", session_id: "gone" }],
    ["another scope", "lens/traces", { agent_name: "a", session_id: "gone" }],
    [scope, "secrets", { agent_name: "a" }],
  ]
  const pruned = invalidateSelections(saved, scope, [{ agent_name: "a", session_id: "gone" }])
  assert.deepEqual(
    pruned.slice(0, 2).map((entry) => entry[2]),
    Array(2).fill({ agent_name: "a" })
  )
  assert.deepEqual(pruned.slice(2), saved.slice(2))
  const removed = invalidateSelections(pruned, scope, [{ agent_name: "a" }])
  assert.deepEqual(removed, saved.slice(2, 4))
})

test("session deletion respects native and external composite identities", () => {
  const saved: SelectionHistory = [
    [scope, "lens/traces", { app_client_id: "one", session_id: "shared-id" }],
    [scope, "lens/mcp", { app_client_id: "one", session_id: "shared-id" }],
    [scope, "lens/traces", { app_client_id: "two", session_id: "shared-id" }],
    [scope, "lens/mcp", { agent_name: "one", session_id: "shared-id" }],
  ]
  const pruned = invalidateSelections(saved, scope, [
    { app_client_id: "one", session_id: "shared-id" },
  ])
  assert.deepEqual(
    pruned.slice(0, 2).map((entry) => entry[2]),
    Array(2).fill({ app_client_id: "one" })
  )
  assert.deepEqual(pruned.slice(2), saved.slice(2))
})

test("navigation marks only inherited choices and removes hints from committed URLs", () => {
  const selected = { agent_name: "agent", session_id: "saved-session" }
  const url = selectionURL("/page", new URLSearchParams("sort_by=name"), selected, true, {
    agent_name: "agent",
  })
  assert.equal(new URL(url, "http://test").searchParams.get("__remembered"), "session_id")
  assert.equal(
    new URL(
      selectionURL("/page", new URLSearchParams(url.split("?")[1]), selected, false),
      "http://test"
    ).searchParams.has("__remembered"),
    false
  )
})
test("missing detail routes recover within their directory without repeating deleted IDs", () => {
  const root = "/orgs/org/workspaces/workspace"
  const cases = [
    [`${root}/agents/deleted/sharing`, `${root}/agents`],
    [`${root}/agents/deleted/sessions/session`, `${root}/sessions/new`],
    ["/orgs/org/roles/deleted/permissions", "/orgs/org/roles"],
    ["/orgs/org/users/deleted", "/orgs/org/users/status/active"],
    ["/orgs/org/workspaces/manage/deleted/inherited/skills", "/orgs/org/workspaces"],
    [root, "/orgs/org"],
    ["/orgs/deleted", "/settings/account"],
  ] as const
  for (const [path, fallback] of cases) {
    assert.equal(routeFallback(path), fallback)
  }
})
