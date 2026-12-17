"use client"

import { useState, useTransition, type ReactNode } from "react"
import { CalendarDays, Clock3, Trash2, UserRound } from "lucide-react"
import { toast } from "sonner"
import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { LoadingButton } from "@/components/interior/loading-button"
import { UserIdentity } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import {
  MultiSelectDropdown,
  type MultiSelectDropdownOption,
} from "@/components/ui/multi-select-dropdown"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { RelativeDateTime } from "@/components/ui/table"
import type { APIKeyRow } from "@/data/api-key.queries"
import { revokeAPIKeyFormAction, setAPIKeyTargetsAction } from "./actions"
import { APIKeyMark, targetLabel, type AgentAppearances } from "./api-key-table"

export function APIKeySheet({
  workspaceId,
  apiKey,
  appearances,
  agentOptions,
  onClose,
  onRevoke,
  children,
}: {
  workspaceId: string
  apiKey: APIKeyRow
  appearances: AgentAppearances
  agentOptions: MultiSelectDropdownOption[]
  onClose: () => void
  onRevoke: () => void
  children: ReactNode
}) {
  const saved = apiKey.targets.map((target) => target.agentName)
  // Keep Agents the owner can no longer use in the list, so they can still be removed.
  const options = [
    ...agentOptions,
    ...saved
      .filter((name) => !agentOptions.some((option) => option.value === name))
      .map((name) => ({
        iconElement: <AgentAvatar appearance={appearances.get(name)} />,
        label: name,
        value: name,
      })),
  ]
  const [agentNames, setAgentNames] = useState(saved)
  const [error, setError] = useState<string>()
  const [pending, startTransition] = useTransition()
  const unchanged =
    agentNames.length === saved.length && agentNames.every((name) => saved.includes(name))
  const save = () =>
    startTransition(async () => {
      const result = await setAPIKeyTargetsAction(
        { workspaceId },
        {
          keyID: apiKey.id,
          previous: apiKey.targets,
          targets: agentNames.map((agentName) => ({ agentName, workflowName: "" })),
        }
      )
      if (result.error) return setError(result.error.message)
      toast.success("Access updated")
      onClose()
    })

  return (
    <Sheet open onOpenChange={(open) => !open && onClose()}>
      <SheetContent
        size="md"
        // Focus the panel rather than the first date, whose tooltip would open.
        onOpenAutoFocus={(event) => {
          event.preventDefault()
          if (event.currentTarget instanceof HTMLElement) event.currentTarget.focus()
        }}
      >
        <SheetHeader>
          <SheetTitle className="flex min-w-0 items-center gap-3">
            <APIKeyMark />
            <span className="truncate">{apiKey.name}</span>
          </SheetTitle>
          <SheetDescription>
            OpenCode key · <code>{apiKey.start}…</code>
          </SheetDescription>
        </SheetHeader>
        <SheetBody>
          <FieldGroup>
            <FieldGroup className="grid grid-cols-3">
              <Field>
                <FieldLabel>
                  <UserRound aria-hidden className="size-4 text-muted-foreground" />
                  Owner
                </FieldLabel>
                <UserIdentity {...apiKey.owner} secondary={false} />
              </Field>
              <Field>
                <FieldLabel>
                  <CalendarDays aria-hidden className="size-4 text-muted-foreground" />
                  Created
                </FieldLabel>
                <FieldDescription>
                  <RelativeDateTime value={apiKey.createdAt} />
                </FieldDescription>
              </Field>
              <Field>
                <FieldLabel>
                  <Clock3 aria-hidden className="size-4 text-muted-foreground" />
                  Expires
                </FieldLabel>
                <FieldDescription>
                  {apiKey.expiresAt ? <RelativeDateTime value={apiKey.expiresAt} /> : "Never"}
                </FieldDescription>
              </Field>
            </FieldGroup>
            {apiKey.owned ? (
              <Field data-invalid={!agentNames.length || Boolean(error)}>
                <FieldLabel htmlFor="api-key-targets">Agents</FieldLabel>
                <MultiSelectDropdown
                  id="api-key-targets"
                  invalid={!agentNames.length || Boolean(error)}
                  onValueChangeAction={(next) => {
                    setAgentNames(next)
                    setError(undefined)
                  }}
                  options={options}
                  placeholder="Select Agents"
                  searchPlaceholder="Search agents…"
                  value={agentNames}
                />
                <FieldDescription>
                  {agentNames.length
                    ? "Changes apply right away. The key stays the same."
                    : "A key must reach at least one Agent. Revoke it instead."}
                </FieldDescription>
                <FieldError errors={[error ? { message: error } : undefined]} />
              </Field>
            ) : (
              <Field>
                <FieldLabel>Agents</FieldLabel>
                <ul className="flex flex-col gap-2">
                  {apiKey.targets.map((target) => (
                    <li key={targetLabel(target)} className="flex min-w-0 items-center gap-2">
                      <AgentAvatar appearance={appearances.get(target.agentName)} />
                      <span className="truncate">{targetLabel(target)}</span>
                    </li>
                  ))}
                </ul>
                <FieldDescription>
                  Only the owner can change what this key reaches.
                </FieldDescription>
              </Field>
            )}
            {children}
          </FieldGroup>
        </SheetBody>
        <SheetFooter className="flex-row justify-between">
          <Button variant="destructive" onClick={onRevoke}>
            <Trash2 data-icon="inline-start" />
            Revoke
          </Button>
          {apiKey.owned ? (
            <LoadingButton
              pending={pending}
              disabled={!agentNames.length || unchanged}
              onClick={save}
            >
              Save
            </LoadingButton>
          ) : null}
        </SheetFooter>
      </SheetContent>
    </Sheet>
  )
}

export function RevokeAPIKeyDialog({
  apiKey,
  onClose,
}: {
  apiKey: APIKeyRow
  onClose: () => void
}) {
  const reach = apiKey.targets.length === 1 ? "the Agent" : `all ${apiKey.targets.length} Agents`
  return (
    <ConfirmDeleteDialog
      open
      onOpenChange={(open) => !open && onClose()}
      title={`Revoke ${apiKey.name}?`}
      description={`The key stops working immediately for ${reach} it reaches. Work already dispatched may finish.`}
      action={revokeAPIKeyFormAction}
      success="API key revoked"
      fields={{ keyID: apiKey.id }}
      confirm={
        <>
          <Trash2 data-icon="inline-start" />
          Revoke
        </>
      }
    />
  )
}
