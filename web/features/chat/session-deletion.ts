import {
  queryOptions,
  skipToken,
  useQuery,
  type Query,
  type QueryClient,
} from "@tanstack/react-query"
import type { FormState } from "@/data/types"

type Deletion = "deleting" | "deleted" | null

const deletionOptions = (workspaceId: string, agentName: string, sessionId?: string) =>
  queryOptions<Deletion>({
    queryKey: ["chatDeletion", workspaceId, agentName, sessionId],
    queryFn: skipToken,
  })

export function useSessionDeletion(workspaceId: string, agentName: string, sessionId?: string) {
  return useQuery(deletionOptions(workspaceId, agentName, sessionId)).data
}

export function sessionDeletion(
  client: QueryClient,
  workspaceId: string,
  agentName: string,
  sessionId: string
) {
  return client.getQueryData(deletionOptions(workspaceId, agentName, sessionId).queryKey)
}

// Watch events can arrive before React has disabled the mounted observers.
export function watchedSessionQueries(
  client: QueryClient,
  workspaceId: string,
  ...reads: string[]
) {
  return {
    predicate: ({ queryKey: [read, workspace, agent, id] }: Query) =>
      workspace === workspaceId &&
      typeof read === "string" &&
      reads.includes(read) &&
      typeof agent === "string" &&
      typeof id === "string" &&
      !sessionDeletion(client, workspaceId, agent, id),
  }
}

export function sessionReads(workspaceId: string, agentName: string, sessionId: string) {
  return ({ queryKey: key }: Query) => {
    if (key[0] === "opencode")
      return key[2] === workspaceId && key[3] === agentName && key[4] === sessionId
    return (
      (key[0] === "chatSessionState" || key[0] === "chatInputs" || key[0] === "chatBackground") &&
      key[1] === workspaceId &&
      key[2] === agentName &&
      key[3] === sessionId
    )
  }
}

export async function deleteChatSession(
  client: QueryClient,
  workspaceId: string,
  agentName: string,
  sessionId: string,
  action: () => Promise<FormState>
) {
  const key = deletionOptions(workspaceId, agentName, sessionId).queryKey
  const reads = { predicate: sessionReads(workspaceId, agentName, sessionId) }
  client.setQueryData(key, "deleting")
  let deleted = false
  try {
    await client.cancelQueries(reads)
    const result = await action()
    deleted = !!result.success
    return result
  } finally {
    client.setQueryData(key, deleted ? "deleted" : null)
    if (!deleted) void client.invalidateQueries(reads)
  }
}
