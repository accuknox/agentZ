import "server-only"

import { privateCall, gatewayPage } from "./gateway"
import { allPages } from "@/lib/gateway/call"
import { cacheLife, cacheTag } from "next/cache"
import {
  getAgentOwner,
  listAgentAccessTargets,
  listAgentShares,
  listAgents,
  type Agent,
  type AgentAccessTarget,
  type AgentOwner,
  type AgentShare,
  type ListAgentsData,
} from "@/lib/gateway/client"
import type { GatewayResult, ListAgentActionResponse } from "@/data/types"
import { agentsTag } from "@/data/cache"

export type AgentShareTarget = AgentAccessTarget

export type AgentShareRow = AgentShare & {
  target_label: string
  target_email?: string
  target_image?: string
  created_by_label: string
  created_by_email?: string
  created_by_image?: string
}

type WorkspaceAgentDetail = {
  agent: Agent
  owner: AgentOwner
  ownerTarget?: AgentAccessTarget
  ownerLabel: string
  creatorTarget?: AgentAccessTarget
  creatorLabel: string
  ownerCandidates: AgentAccessTarget[]
  users: AgentAccessTarget[]
  teams: AgentAccessTarget[]
  shares: AgentShareRow[]
  sharesNextPageToken: string
}

export async function listAgentsCachedQuery(
  query: ListAgentsData["query"] | undefined,
  workspaceId: string
): Promise<ListAgentActionResponse> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(agentsTag, `${agentsTag}:${workspaceId}`)

  return gatewayPage(
    "agents",
    listAgents({ ...privateCall(workspaceId), query }),
    (data) => data.agents
  )
}

export async function listAllAgentsCachedQuery(
  workspaceId: string
): Promise<ListAgentActionResponse> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(agentsTag, `${agentsTag}:${workspaceId}`)

  const call = privateCall(workspaceId)
  const { data, error } = await allPages(
    (query) => listAgents({ ...call, query: { ...query, sort_by: "name" } }),
    (page) => page.agents
  )
  return error
    ? { error, agents: undefined }
    : { agents: data, error: undefined, nextPageToken: "" }
}

export async function getWorkspaceAgent(
  workspaceId: string,
  agentName: string
): Promise<GatewayResult<Agent> | undefined> {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(agentsTag, `${agentsTag}:${workspaceId}`, `${agentsTag}:${workspaceId}:${agentName}`)

  const { client, auth } = privateCall(workspaceId)
  const agents = await listAgents({ query: { agent_name: [agentName], limit: 1 }, client, auth })
  if (agents.error) return { data: undefined, error: agents.error }
  const agent = agents.data?.agents.find((item) => item.name === agentName)
  return agent ? { data: agent, error: undefined } : undefined
}

export async function getWorkspaceAgentDetail(
  workspaceId: string,
  agentName: string,
  sharing?: { pageToken?: string }
): Promise<GatewayResult<WorkspaceAgentDetail> | undefined> {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(agentsTag, `${agentsTag}:${workspaceId}`, `${agentsTag}:${workspaceId}:${agentName}`)

  const result = await getWorkspaceAgent(workspaceId, agentName)
  if (!result || result.error) return result
  const agent = result.data
  const { client, auth } = privateCall(workspaceId)

  const canManageAccess = agent.capabilities.share || agent.capabilities.manage_ownership
  const [owner, targets, shares] = await Promise.all([
    getAgentOwner({ path: { agentName }, client, auth }),
    canManageAccess ? listAgentAccessTargets({ path: { agentName }, client, auth }) : undefined,
    sharing && agent.capabilities.share
      ? listAgentShares({
          path: { agentName },
          query: { limit: 50, page_token: sharing.pageToken },
          client,
          auth,
        })
      : undefined,
  ])
  if (owner.error) {
    return { data: undefined, error: owner.error }
  }
  if (targets?.error) return { data: undefined, error: targets.error }
  if (shares?.error) return { data: undefined, error: shares.error }

  const accessTargets = targets?.data.targets ?? []
  const targetsByID = new Map(accessTargets.map((target) => [target.id, target]))
  const shareRows = shares?.data.shares ?? []

  return {
    error: undefined,
    data: {
      agent,
      creatorTarget: targetsByID.get(owner.data.creator_user_id),
      creatorLabel:
        targetsByID.get(owner.data.creator_user_id)?.label ?? owner.data.creator_user_id,
      owner: owner.data,
      ownerTarget: targetsByID.get(owner.data.owner_user_id),
      ownerLabel: targetsByID.get(owner.data.owner_user_id)?.label ?? owner.data.owner_user_id,
      ownerCandidates: accessTargets.filter((target) => target.kind === "user" && target.can_own),
      shares: shareRows.map((share) => {
        const targetID = share.target_user_id ?? share.target_team_id
        const target = targetID ? targetsByID.get(targetID) : undefined
        const creator = targetsByID.get(share.created_by)
        return {
          ...share,
          created_by_email: creator?.email ?? undefined,
          created_by_image: creator?.image ?? undefined,
          created_by_label: creator?.label ?? share.created_by,
          target_email: target?.email ?? undefined,
          target_image: target?.image ?? undefined,
          target_label: target?.label ?? targetID ?? "Unknown target",
        }
      }),
      sharesNextPageToken: shares?.data.next_page_token ?? "",
      teams: accessTargets.filter(
        (target) => target.kind === "team" && target.capabilities.length > 0
      ),
      users: accessTargets.filter(
        (target) => target.kind === "user" && target.capabilities.length > 0
      ),
    },
  }
}
