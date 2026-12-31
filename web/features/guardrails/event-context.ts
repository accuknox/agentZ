import { getGuardrailEvent, getWorkspace } from "@/lib/gateway/client"
import { readSpanDetail } from "@/features/lens/queries"
import { browserCall } from "@/lib/gateway/call"

/** Read the correlated operation through its workspace's Lens permissions. */
export async function readGuardrailEventContext(eventId: string, workspaceId?: string) {
  const result = await getGuardrailEvent({
    path: { eventId },
    ...(workspaceId ? browserCall(workspaceId) : {}),
  })
  if (result.error) return { error: result.error }
  const source = result.data.trace_source
  const sourceWorkspaceId = source?.workspace_id || result.data.workspace_id
  if (!sourceWorkspaceId)
    return {
      error: {
        code: "not_found",
        message: "No accessible model call could be matched to this evaluation.",
      },
    }
  const [workspace, span] = await Promise.all([
    getWorkspace({
      path: { workspaceId: sourceWorkspaceId },
      ...browserCall(sourceWorkspaceId),
    }),
    source
      ? readSpanDetail(
          {
            subject: source.agent_name
              ? { kind: "agent", name: source.agent_name, sessionId: source.session_id }
              : {
                  kind: "app",
                  clientID: source.client_id,
                  name: result.data.subject_name || source.client_id,
                },
            traceID: source.trace_id,
            spanID: source.span_id,
            operationID: source.operation_id,
          },
          browserCall(sourceWorkspaceId)
        )
      : undefined,
  ])
  if (workspace.error) return { error: workspace.error }
  return {
    data: {
      source,
      requestBody: result.data.request_body,
      gap: result.data.request_gap ?? span?.data?.gap,
      workspaceSlug: workspace.data.slug,
      workspaceName: workspace.data.name,
      span: span?.data,
      contentError: source
        ? span?.error?.message
        : "No accessible model call could be matched to this evaluation.",
    },
  }
}
