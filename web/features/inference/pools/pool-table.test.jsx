import { expect, mock, test } from "bun:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderToStaticMarkup } from "react-dom/server"

mock.module("./actions", () => ({ deleteInferencePoolAction: mock() }))
mock.module("@/components/table-pagination", () => ({ TokenTablePagination: () => null }))

const { InferencePoolTable } = await import("./pool-table")

test("pool rows resolve same-named providers in the member's scope", () => {
  const providers = [
    { id: "shared", scope: "Organisation", display_name: "Central", catalog_provider: "openai" },
    { id: "shared", scope: "Workspace", display_name: "Local", catalog_provider: "anthropic" },
  ]
  const pools = providers.map(({ scope }) => ({
    id: scope,
    display_name: scope,
    state: "Ready",
    updated_at: "2026-01-01T00:00:00Z",
    members: [{ scope, provider: "shared", model: "model" }],
  }))
  const html = renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <InferencePoolTable
        canCreate={false}
        page={{ pools, providers, nextPageToken: "" }}
        scope={{ basePath: "", workspaceId: "ws" }}
      />
    </QueryClientProvider>
  )
  expect(html.match(/(?:Central|Local) \/ model/g)).toEqual(["Central / model", "Local / model"])
})
