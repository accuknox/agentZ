"use client"

import { useState, type ReactNode } from "react"
import { KeyRound, Plus } from "lucide-react"
import { AdministrationState } from "@/components/administration"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import type { APIKeyRow } from "@/data/api-key.queries"
import { APIKeySheet, RevokeAPIKeyDialog } from "@/features/api-keys/api-key-sheet"
import { APIKeyTable, APIKeyTableSkeleton } from "@/features/api-keys/api-key-table"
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
  const [creating, setCreating] = useState(false)
  const [openID, setOpenID] = useState<string>()
  const [revokingID, setRevokingID] = useState<string>()
  const appearances = new Map(agents.map((agent) => [agent.name, agent.appearance]))
  const agentOptions = agents.map((agent) => ({
    iconElement: <AgentAvatar appearance={agent.appearance} />,
    label: agent.name,
    value: agent.name,
  }))
  const reaching = keys.filter((key) =>
    key.targets.some((target) => target.agentName === agentName)
  )
  const opened = keys.find((key) => key.id === openID)
  const revoking = keys.find((key) => key.id === revokingID)
  const open = (key: APIKeyRow) => setOpenID(key.id)
  const revoke = (key: APIKeyRow) => setRevokingID(key.id)

  return (
    <APIKeysSection
      action={
        <Button variant="outline" onClick={() => setCreating(true)}>
          <Plus aria-hidden data-icon="inline-start" />
          Create API key
        </Button>
      }
    >
      <APIKeyTable
        keys={reaching}
        appearances={appearances}
        onOpen={open}
        onRevoke={revoke}
        emptyState={
          <div className="-mx-4 flex flex-col md:-mx-6">
            <AdministrationState
              kind="welcome"
              icon={KeyRound}
              title="No API keys"
              description={`Create a key to chat with ${agentName} from OpenCode.`}
            />
          </div>
        }
      />
      {creating ? (
        <CreateOpenCodeKeySheet
          workspaceId={workspaceId}
          agentName={agentName}
          agentOptions={agentOptions}
          keys={keys}
          mobileURL={mobileURL}
          serverURL={serverURL}
          onClose={() => setCreating(false)}
        />
      ) : null}
      {opened ? (
        <APIKeySheet
          key={opened.id}
          workspaceId={workspaceId}
          apiKey={opened}
          appearances={appearances}
          agentOptions={agentOptions}
          onClose={() => setOpenID(undefined)}
          onRevoke={() => revoke(opened)}
        >
          <OpenCodeKeySetup serverURL={serverURL} mobileURL={mobileURL} agentName={agentName} />
        </APIKeySheet>
      ) : null}
      {revoking ? (
        <RevokeAPIKeyDialog apiKey={revoking} onClose={() => setRevokingID(undefined)} />
      ) : null}
    </APIKeysSection>
  )
}

export function AgentAPIKeysSkeleton() {
  return (
    <APIKeysSection action={<Skeleton className="h-8 w-36 rounded-lg" />}>
      <APIKeyTableSkeleton />
    </APIKeysSection>
  )
}

function APIKeysSection({ action, children }: { action: ReactNode; children: ReactNode }) {
  return (
    <section
      className="flex min-w-0 flex-col gap-5 px-4 pb-6 md:px-6"
      aria-labelledby="agent-api-keys"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h2 id="agent-api-keys" className="text-base font-semibold">
            API keys
          </h2>
          <p className="max-w-lg text-sm text-muted-foreground">
            Chat with this Agent from OpenCode. One key can reach several Agents.
          </p>
        </div>
        {action}
      </div>
      {children}
    </section>
  )
}
