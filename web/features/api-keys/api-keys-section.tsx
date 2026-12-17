"use client"

import { useState, type ReactNode } from "react"
import { KeyRound, Plus, Webhook } from "lucide-react"
import { AdministrationState } from "@/components/administration"
import { Button } from "@/components/ui/button"
import type { MultiSelectDropdownOption } from "@/components/ui/multi-select-dropdown"
import { Skeleton } from "@/components/ui/skeleton"
import type { APIKeyRow } from "@/data/api-key.queries"
import { APIKeySheet, RevokeAPIKeyDialog } from "./api-key-sheet"
import { APIKeyTable, APIKeyTableSkeleton, type APIKeyKind } from "./api-key-table"
import type { AgentAppearances } from "./targets"

export function APIKeysSection({
  kind,
  workspaceId,
  keys,
  appearances,
  options,
  emptyDescription,
  renderCreate,
  setup,
  children,
}: {
  kind: APIKeyKind
  workspaceId: string
  keys: APIKeyRow[]
  appearances: AgentAppearances
  options: MultiSelectDropdownOption[]
  emptyDescription: string
  renderCreate: (onClose: () => void) => ReactNode
  setup: ReactNode
  children?: ReactNode
}) {
  const [creating, setCreating] = useState(false)
  const [openID, setOpenID] = useState<string>()
  const [revokingID, setRevokingID] = useState<string>()
  const opened = keys.find((key) => key.id === openID)
  const revoking = keys.find((key) => key.id === revokingID)

  return (
    <Section
      kind={kind}
      action={
        <Button variant="outline" onClick={() => setCreating(true)}>
          <Plus aria-hidden data-icon="inline-start" />
          Create API key
        </Button>
      }
    >
      {children}
      <APIKeyTable
        kind={kind}
        keys={keys}
        appearances={appearances}
        onOpen={(key) => setOpenID(key.id)}
        onRevoke={(key) => setRevokingID(key.id)}
        emptyState={
          <div className="-mx-4 flex flex-col md:-mx-6">
            <AdministrationState
              kind="welcome"
              icon={kind === "webhook" ? Webhook : KeyRound}
              title="No API keys"
              description={emptyDescription}
            />
          </div>
        }
      />
      {creating ? renderCreate(() => setCreating(false)) : null}
      {opened ? (
        <APIKeySheet
          key={opened.id}
          kind={kind}
          workspaceId={workspaceId}
          apiKey={opened}
          appearances={appearances}
          targetOptions={options}
          onClose={() => setOpenID(undefined)}
          onRevoke={() => setRevokingID(opened.id)}
        >
          {setup}
        </APIKeySheet>
      ) : null}
      {revoking ? (
        <RevokeAPIKeyDialog
          kind={kind}
          apiKey={revoking}
          targetCount={revoking.targets.length}
          onClose={() => setRevokingID(undefined)}
        />
      ) : null}
    </Section>
  )
}

export function APIKeysSectionSkeleton({ kind }: { kind: APIKeyKind }) {
  return (
    <Section kind={kind} action={<Skeleton className="h-8 w-36 rounded-lg" />}>
      {kind === "webhook" ? <Skeleton className="h-14 w-full max-w-2xl" /> : null}
      <APIKeyTableSkeleton kind={kind} />
    </Section>
  )
}

function Section({
  kind,
  action,
  children,
}: {
  kind: APIKeyKind
  action: ReactNode
  children: ReactNode
}) {
  const webhook = kind === "webhook"
  return (
    <section className="flex min-w-0 flex-col gap-5 px-4 pb-6 md:px-6" aria-labelledby="api-keys">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h2 id="api-keys" className="text-base font-semibold">
            {webhook ? "Webhook" : "API keys"}
          </h2>
          <p className="max-w-lg text-sm text-muted-foreground">
            {webhook
              ? "Start this workflow from another system with an HTTP POST. The JSON body becomes the run’s input."
              : "Chat with this Agent from OpenCode. One key can reach several Agents."}
          </p>
        </div>
        {action}
      </div>
      {children}
    </section>
  )
}
