"use client"

import { useState, useTransition, type ComponentProps, type ReactNode } from "react"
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
import { parseTarget, targetKey } from "@/lib/validation/api-key"
import { revokeAPIKeyFormAction, setAPIKeyTargetsAction } from "./actions"
import { APIKeyMark, type APIKeyKind } from "./api-key-table"
import { targetLabel, type AgentAppearances, targetOption } from "./targets"

export function APIKeySheet({
  kind,
  workspaceId,
  apiKey,
  appearances,
  targetOptions,
  onClose,
  onRevoke,
  children,
}: {
  kind: APIKeyKind
  workspaceId: string
  apiKey: APIKeyRow
  appearances: AgentAppearances
  targetOptions: MultiSelectDropdownOption[]
  onClose: () => void
  onRevoke: () => void
  children: ReactNode
}) {
  const webhook = kind === "webhook"
  const label = webhook ? "Workflows" : "Agents"
  const [previous] = useState(apiKey.targets)
  const saved = new Set(previous.map(targetKey))
  // Keep inaccessible targets selectable so their owner can still remove them.
  const available = new Set(targetOptions.map((option) => option.value))
  const options = [
    ...targetOptions,
    ...previous
      .filter((target) => !available.has(targetKey(target)))
      .map((target) => targetOption(target, appearances)),
  ]
  const [selected, setSelected] = useState([...saved])
  const [error, setError] = useState<string>()
  const [pending, startTransition] = useTransition()
  const unchanged = selected.length === saved.size && selected.every((value) => saved.has(value))
  const save = () =>
    startTransition(async () => {
      const result = await setAPIKeyTargetsAction(
        { workspaceId },
        {
          keyID: apiKey.id,
          previous,
          targets: selected.map(parseTarget),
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
            <APIKeyMark kind={kind} />
            <span className="truncate">{apiKey.name}</span>
          </SheetTitle>
          <SheetDescription>
            {webhook ? "Webhook" : "OpenCode"} key · <code>{apiKey.start}…</code>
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
              <Field data-invalid={!selected.length || Boolean(error)}>
                <FieldLabel htmlFor="api-key-targets">{label}</FieldLabel>
                <MultiSelectDropdown
                  id="api-key-targets"
                  disabled={pending}
                  invalid={!selected.length || Boolean(error)}
                  onValueChangeAction={(next) => {
                    setSelected(next)
                    setError(undefined)
                  }}
                  options={options}
                  placeholder={webhook ? "Select workflows" : "Select Agents"}
                  searchPlaceholder={webhook ? "Search workflows…" : "Search agents…"}
                  value={selected}
                />
                <FieldDescription>
                  {selected.length
                    ? "Changes apply right away. The key stays the same."
                    : `A key must reach at least one ${webhook ? "workflow" : "Agent"}. Revoke it instead.`}
                </FieldDescription>
                <FieldError errors={[error ? { message: error } : undefined]} />
              </Field>
            ) : (
              <Field>
                <FieldLabel>{label}</FieldLabel>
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
          <Button variant="destructive" disabled={pending} onClick={onRevoke}>
            <Trash2 data-icon="inline-start" />
            Revoke
          </Button>
          {apiKey.owned ? (
            <LoadingButton
              pending={pending}
              disabled={!selected.length || unchanged}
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
  kind,
  apiKey,
  targetCount,
  onClose,
}: {
  kind: APIKeyKind
  apiKey: Pick<APIKeyRow, "id" | "name">
  targetCount: number
  onClose: () => void
}) {
  const target = kind === "webhook" ? "workflow" : "Agent"
  const reach = targetCount === 1 ? `the ${target}` : `all ${targetCount} ${target}s`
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

export function RevokeAPIKeyButton(
  props: Omit<ComponentProps<typeof RevokeAPIKeyDialog>, "onClose">
) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button size="sm" variant="outline" onClick={() => setOpen(true)}>
        Revoke
      </Button>
      {open ? <RevokeAPIKeyDialog {...props} onClose={() => setOpen(false)} /> : null}
    </>
  )
}
