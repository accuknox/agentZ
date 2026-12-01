"use client"

import { experimental_streamedQuery as streamedQuery, queryOptions } from "@tanstack/react-query"
import { watchAgentsQueryOptions } from "@/components/agent-readiness"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { follow } from "@/lib/stream"
import {
  getChatSessionState,
  watchChatSessions,
  type WatchChatSessionsEvent,
} from "@/lib/gateway/client"

export function threadStateOptions(
  workspaceId: string,
  agentName: string,
  sessionId: string,
  userId: string
) {
  return queryOptions({
    queryKey: ["chatSessionState", workspaceId, agentName, sessionId, userId],
    queryFn: async ({ signal }) => {
      const result = await getChatSessionState({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName, sessionId },
        signal,
      })
      if (result.error) throw new Error(result.error.message)
      return result.data
    },
    enabled: Boolean(sessionId && userId),
    staleTime: Infinity,
  })
}

export function chatSessionWatchOptions(workspaceId: string, userId: string) {
  return queryOptions({
    queryKey: ["watchChatSessions", workspaceId, userId],
    queryFn: streamedQuery<WatchChatSessionsEvent, number, ["watchChatSessions", string, string]>({
      initialValue: 0,
      refetchMode: "append",
      reducer: (revision) => revision + 1,
      streamFn: async function* ({ signal, client, queryKey }) {
        const changed = (restarted: boolean) => {
          const state = ["chatSessionState", workspaceId]
          void client
            .cancelQueries({ queryKey: state })
            .then(() => client.invalidateQueries({ queryKey: state }))
          if (restarted)
            void client.invalidateQueries({
              queryKey: watchAgentsQueryOptions(workspaceId).queryKey,
            })
        }
        let opened = false
        const events = follow(signal, async (connection) => {
          // The gateway announces only changes, so a reopened stream counts as
          // one: whatever changed while it was closed is read again.
          if (opened) {
            client.setQueryData<number>(queryKey, (revision = 0) => revision + 1)
            changed(true)
          }
          opened = true
          const { stream } = await watchChatSessions({
            baseUrl: await getGatewayBaseURL(),
            headers: { "X-AgentZ-Workspace-ID": workspaceId },
            signal: connection,
            sseMaxRetryAttempts: 1,
          })
          return stream
        })
        for await (const event of events) {
          changed(event.revision === "0")
          yield event
        }
      },
    }),
    refetchOnMount: "always",
    refetchOnReconnect: "always",
    refetchOnWindowFocus: false,
    staleTime: Infinity,
  })
}
