"use client"

import type { ReactNode } from "react"
import { CalendarDays, Clock3, Trash2, UserRound } from "lucide-react"
import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { UserIdentity } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field"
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
import { revokeAPIKeyFormAction } from "./actions"
import { APIKeyMark, targetLabel, type AgentAppearances } from "./api-key-table"

export function APIKeySheet({
  apiKey,
  appearances,
  onClose,
  onRevoke,
  children,
}: {
  apiKey: APIKeyRow
  appearances: AgentAppearances
  onClose: () => void
  onRevoke: () => void
  children: ReactNode
}) {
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
            </Field>
            {children}
          </FieldGroup>
        </SheetBody>
        <SheetFooter className="flex-row">
          <Button variant="destructive" onClick={onRevoke}>
            <Trash2 data-icon="inline-start" />
            Revoke
          </Button>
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
