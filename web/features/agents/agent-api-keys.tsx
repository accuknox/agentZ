"use client"

import type { APIKeyRow } from "@/data/api-key.queries"
import { APIKeysSection, APIKeysSectionSkeleton } from "@/features/api-keys/api-keys-section"
import { targetOption } from "@/features/api-keys/targets"
import { CreateOpenCodeKeySheet, OpenCodeKeySetup } from "@/features/api-keys/opencode"
import type { Agent } from "@/lib/gateway/client"

/** AgentAPIKeys lists the viewer's OpenCode keys that reach one Agent and shows how to connect with them. */
export function AgentAPIKeys({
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
  const reaching = keys.filter((key) =>
    key.targets.some((target) => target.agentName === agentName)
  )

  return (
    <APIKeysSection
      kind="opencode"
      workspaceId={workspaceId}
      keys={reaching}
      appearances={appearances}
      options={agentOptions}
      emptyDescription={`Create a key to chat with ${agentName} from OpenCode.`}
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

export function AgentAPIKeysSkeleton() {
  return <APIKeysSectionSkeleton kind="opencode" />
}
