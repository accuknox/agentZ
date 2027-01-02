import { queryOptions } from "@tanstack/react-query"
import { runBrowser } from "@/lib/gateway/client"

const viewerKey = "agentz.browser.viewer"
let fallbackViewer: string | undefined

// Control belongs to this window. The ID survives a refresh so an unfinished
// private session can be recovered, and is never shared with other windows.
export function browserViewer() {
  try {
    const id = sessionStorage.getItem(viewerKey) ?? crypto.randomUUID()
    sessionStorage.setItem(viewerKey, id)
    return id
  } catch {
    return (fallbackViewer ??= crypto.randomUUID())
  }
}

export function browserQueryOptions(workspaceId: string, agentName: string, sessionId?: string) {
  return queryOptions({
    queryKey: ["browser", workspaceId, agentName, sessionId],
    queryFn: async ({ signal }) => {
      if (!sessionId) throw new Error("Session is required")
      const { data } = await runBrowser({
        path: { agentName, sessionId },
        query: { viewer: browserViewer() },
        body: { operation: "status" },
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        signal,
        throwOnError: true,
      })
      return data
    },
    retry: false,
  })
}
