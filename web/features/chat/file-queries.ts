import type { FileSystemEntry } from "@opencode/client"
import { queryOptions } from "@tanstack/react-query"
import { toast } from "sonner"
import { readAgentFileRaw } from "@/lib/gateway/client/sdk.gen"
import { createAgentOpencodeClient } from "@/lib/opencode/client"

type Entry = FileSystemEntry & { name: string }

export type EntryAction =
  | { kind: "file"; parent: string }
  | { kind: "directory"; parent: string }
  | { kind: "rename"; entry: Entry }
  | { kind: "delete"; entry: Entry }

export function parentDirectory(path: string) {
  const slash = path.lastIndexOf("/")
  return slash === -1 ? "." : path.slice(0, slash)
}

export async function downloadAgentFile(
  agentName: string,
  workspaceId: string,
  path: string,
  filename: string
): Promise<void> {
  const toastId = toast.loading(`Downloading ${filename}...`)
  try {
    const { data } = await readAgentFileRaw({
      headers: { "X-AgentZ-Workspace-ID": workspaceId },
      parseAs: "blob",
      path: { agentName },
      query: { path },
      throwOnError: true,
    })
    const url = URL.createObjectURL(data)
    try {
      const anchor = document.createElement("a")
      anchor.href = url
      anchor.download = filename
      anchor.click()
    } finally {
      URL.revokeObjectURL(url)
    }
    toast.success("Download started", { id: toastId })
  } catch (error) {
    toast.error("Could not download file", {
      description: error instanceof Error ? error.message : undefined,
      id: toastId,
    })
  }
}

export function agentFilesQueryOptions(
  agentName: string,
  workspaceId: string,
  root: string,
  path: string
) {
  return queryOptions({
    queryFn: async ({ signal }) => {
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      // OpenCode scopes paths to the checkout, but file operations use agent-home paths.
      const rootPath = root === "/home/agentz" ? "." : root.slice("/home/agentz/".length)
      const { data } = await client.file.list(
        {
          location: { directory: root },
          path: path === rootPath ? "." : path.slice(rootPath === "." ? 0 : rootPath.length + 1),
        },
        { signal }
      )
      return data.map((entry): Entry => {
        // Directory paths end with a separator.
        const relative = entry.type === "directory" ? entry.path.slice(0, -1) : entry.path
        return {
          name: relative.slice(relative.lastIndexOf("/") + 1),
          path: rootPath === "." ? relative : `${rootPath}/${relative}`,
          type: entry.type,
        }
      })
    },
    queryKey: ["opencode-files", workspaceId, agentName, root, path],
    staleTime: 60_000,
  })
}

export function agentFileSearchQueryOptions(
  agentName: string,
  workspaceId: string,
  root: string,
  query: string
) {
  return queryOptions({
    queryKey: ["opencode-file-search", workspaceId, agentName, root, query],
    queryFn: async ({ signal }) => {
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      const { data } = await client.file.find(
        { location: { directory: root }, query, type: "file", limit: 100 },
        { signal }
      )
      return data.map((entry) => entry.path)
    },
    enabled: query.length > 0,
    staleTime: 10_000,
  })
}
