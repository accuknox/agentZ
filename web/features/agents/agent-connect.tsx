"use client"

import type { APIKeyRow } from "@/data/api-key.queries"
import { APIKeysSection } from "@/features/api-keys/api-keys-section"
import { targetOption } from "@/features/api-keys/targets"
import {
  CreateOpenCodeKeySheet,
  OpenCodeKeySetup,
  reachesAgent,
} from "@/features/api-keys/opencode"
import type { Agent } from "@/lib/gateway/client"

export function AgentConnect({
  workspaceId,
  agentName,
  agents,
  keys,
  serverURL,
  mobileURL,
}: {
  workspaceId: string
  agentName: string
  agents: Pick<Agent, "name" | "appearance">[]
  keys: APIKeyRow[]
  serverURL: string
  mobileURL?: string
}) {
  const appearances = new Map(agents.map((agent) => [agent.name, agent.appearance]))
  const agentOptions = agents.map(({ name }) =>
    targetOption({ agentName: name, workflowName: "" }, appearances)
  )

  return (
    <APIKeysSection
      kind="opencode"
      workspaceId={workspaceId}
      keys={keys.filter((key) => reachesAgent(key, agentName))}
      appearances={appearances}
      options={agentOptions}
      emptyDescription={`Chat with ${agentName} from another app.`}
      setup={<OpenCodeKeySetup serverURL={serverURL} mobileURL={mobileURL} agentName={agentName} />}
      renderCreate={(onClose) => (
        <CreateOpenCodeKeySheet
          workspaceId={workspaceId}
          agentName={agentName}
          agentOptions={agentOptions}
          keys={keys}
          mobileURL={mobileURL}
          serverURL={serverURL}
          onClose={onClose}
        />
      )}
    />
  )
}
