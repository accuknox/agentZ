"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import Link from "next/link"
import type { Route } from "next"
import { useActionState, useId, useState, useTransition } from "react"
import {
  Activity,
  Bot,
  KeyRound,
  MoreHorizontal,
  PanelsTopLeft,
  Send,
  Shield,
  ShieldPlus,
  UsersRound,
  X,
  CircleAlert,
} from "lucide-react"
import { toast } from "sonner"
import {
  cancelInvitationAction,
  createInvitationAction,
  restoreMembershipAction,
  type InvitationFormState,
} from "@/features/members/actions"
import type { AssignmentOption, ScopedAssignmentOption } from "@/data/members"
import { AlertDescription, Alert } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { CopyButton } from "@/components/interior/copy-button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Field,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
  RequiredIndicator,
} from "@/components/ui/field"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { MultiSelectDropdown } from "@/components/ui/multi-select-dropdown"
import { Spinner } from "@/components/ui/spinner"

export function CreateInvitationDialog({
  orgSlug,
  roles,
  teams,
}: {
  orgSlug: string
  roles: ScopedAssignmentOption[]
  teams: AssignmentOption[]
}) {
  const [open, setOpen] = useState(false)
  const [flow, setFlow] = useState(0)

  return (
    <Dialog
      onOpenChange={(next) => {
        if (next) setFlow((current) => current + 1)
        setOpen(next)
      }}
      open={open}
    >
      <DialogTrigger asChild>
        <Button>
          <Send />
          Create invitation
        </Button>
      </DialogTrigger>
      <CreateInvitationForm key={flow} orgSlug={orgSlug} roles={roles} teams={teams} />
    </Dialog>
  )
}

export function InvitationActions({
  invitationId,
  orgSlug,
}: {
  invitationId: string
  orgSlug: string
}) {
  const [pending, start] = useTransition()

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button aria-label="Invitation actions" size="icon-sm" variant="ghost">
          <MoreHorizontal />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuGroup>
          <DropdownMenuItem
            disabled={pending}
            onSelect={() =>
              start(async () => {
                await cancelInvitationAction(orgSlug, invitationId)
                toast.success("Invitation cancelled")
              })
            }
            variant="destructive"
          >
            {pending ? <Spinner /> : <X />}
            Cancel
          </DropdownMenuItem>
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

export function UserTableActions({
  memberId,
  name,
  orgSlug,
}: {
  memberId: string
  name: string
  orgSlug: string
}) {
  return (
    <div
      className="flex justify-end"
      onClick={(event) => event.stopPropagation()}
      onKeyDown={(event) => event.stopPropagation()}
    >
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button aria-label={`Actions for ${name}`} size="icon" variant="ghost">
            <MoreHorizontal />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="min-w-48">
          <DropdownMenuGroup>
            <DropdownMenuItem asChild className="whitespace-nowrap">
              <Link href={`/orgs/${orgSlug}/users/${memberId}/access` as Route}>
                <Shield />
                Roles and access
              </Link>
            </DropdownMenuItem>
            <DropdownMenuItem asChild className="whitespace-nowrap">
              <Link href={`/orgs/${orgSlug}/users/${memberId}/agents` as Route}>
                <Bot />
                Owned Agents
              </Link>
            </DropdownMenuItem>
            <DropdownMenuItem asChild className="whitespace-nowrap">
              <Link href={`/orgs/${orgSlug}/users/${memberId}/keys` as Route}>
                <KeyRound />
                API keys
              </Link>
            </DropdownMenuItem>
            <DropdownMenuItem asChild className="whitespace-nowrap">
              <Link href={`/orgs/${orgSlug}/users/${memberId}/activity` as Route}>
                <Activity />
                Activity
              </Link>
            </DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function useRestoreMembership(orgSlug: string, memberId: string) {
  const [pending, start] = useTransition()
  const restore = () =>
    start(async () => {
      await restoreMembershipAction(orgSlug, memberId)
      toast.success("User restored")
    })
  return [pending, restore] as const
}

export function RestoreMembershipButton({
  memberId,
  orgSlug,
}: {
  memberId: string
  orgSlug: string
}) {
  const [pending, restore] = useRestoreMembership(orgSlug, memberId)

  return (
    <LoadingButton onClick={restore} pending={pending} type="button" variant="outline">
      <ShieldPlus data-icon="inline-start" />
      Restore Membership
    </LoadingButton>
  )
}

export function DisabledUserActions({
  memberId,
  name,
  orgSlug,
}: {
  memberId: string
  name: string
  orgSlug: string
}) {
  const [pending, restore] = useRestoreMembership(orgSlug, memberId)

  return (
    <div
      className="flex justify-end"
      onClick={(event) => event.stopPropagation()}
      onKeyDown={(event) => event.stopPropagation()}
    >
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button aria-label={`Actions for ${name}`} size="icon" variant="ghost">
            <MoreHorizontal />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuGroup>
            <DropdownMenuItem disabled={pending} onSelect={restore}>
              {pending ? <Spinner /> : <ShieldPlus />}
              Restore
            </DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function CreateInvitationForm({
  orgSlug,
  roles,
  teams,
}: {
  orgSlug: string
  roles: ScopedAssignmentOption[]
  teams: AssignmentOption[]
}) {
  const formId = useId()
  const [roleIds, setRoleIds] = useState<string[]>([])
  const [teamIds, setTeamIds] = useState<string[]>([])
  const [state, submit, pending] = useActionState<InvitationFormState, FormData>(
    async (state, formData) => {
      const result = await createInvitationAction(orgSlug, state, formData)
      if (result.link) toast.success("Invitation created")
      return result
    },
    {}
  )
  const ready = roleIds.length + teamIds.length > 0

  if (state.link) {
    return (
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Invitation created</DialogTitle>
          <DialogDescription>
            Copy this link now. For security, it cannot be shown again.
          </DialogDescription>
        </DialogHeader>
        <InputGroup className="h-10">
          <InputGroupInput
            aria-label="Invitation link"
            className="font-mono text-xs"
            readOnly
            value={state.link}
          />
          <InputGroupAddon align="inline-end">
            <CopyButton content={state.link} label="Copy" />
          </InputGroupAddon>
        </InputGroup>
      </DialogContent>
    )
  }

  return (
    <DialogContent className="sm:max-w-xl">
      <DialogHeader>
        <DialogTitle>Create invitation</DialogTitle>
        <DialogDescription>
          Create a one-time link that expires after 48 hours. Any signed-in user with the link can
          join with the selected access.
        </DialogDescription>
      </DialogHeader>
      <form action={submit} className="flex min-w-0 flex-col gap-5" id={formId}>
        {roleIds.map((id) => (
          <input key={id} name="role_ids" type="hidden" value={id} />
        ))}
        {teamIds.map((id) => (
          <input key={id} name="team_ids" type="hidden" value={id} />
        ))}
        <FieldSet>
          <FieldLegend variant="label">
            Initial access <RequiredIndicator />
          </FieldLegend>
          <p className="text-sm text-muted-foreground">Select at least one direct role or team.</p>
          <FieldGroup className="grid sm:grid-cols-2">
            <Field>
              <FieldLabel htmlFor={`${formId}-roles`}>Direct roles</FieldLabel>
              <MultiSelectDropdown
                emptyMessage="No roles available."
                footer={
                  roles.length === 1 ? (
                    <p className="px-3 pt-2 pb-3 text-xs leading-relaxed text-muted-foreground">
                      See only one role? You can create additional roles{" "}
                      <Link
                        className="rounded-sm text-primary underline underline-offset-4 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring"
                        href={`/orgs/${orgSlug}/roles/new`}
                      >
                        here
                      </Link>
                    </p>
                  ) : null
                }
                id={`${formId}-roles`}
                onValueChangeAction={setRoleIds}
                options={roles.map((role) => ({
                  badge: role.workspace ?? role.scope,
                  badgeIcon: role.workspace ? PanelsTopLeft : undefined,
                  group: role.scope,
                  icon: Shield,
                  label: role.name,
                  value: role.id,
                }))}
                placeholder="Select direct roles"
                searchPlaceholder="Search roles…"
                value={roleIds}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor={`${formId}-teams`}>Teams</FieldLabel>
              <MultiSelectDropdown
                emptyMessage="No teams available."
                id={`${formId}-teams`}
                onValueChangeAction={setTeamIds}
                options={teams.map((team) => ({
                  icon: UsersRound,
                  label: team.name,
                  value: team.id,
                }))}
                placeholder="Select teams"
                searchPlaceholder="Search teams…"
                value={teamIds}
              />
            </Field>
          </FieldGroup>
        </FieldSet>
        {state.error ? (
          <Alert variant="destructive">
            <CircleAlert aria-hidden="true" />
            <AlertDescription>{state.error}</AlertDescription>
          </Alert>
        ) : null}
        <div className="flex justify-end">
          <LoadingButton
            pending={pending}
            pendingLabel={"Saving…"}
            disabled={!ready || pending}
            type="submit"
          >
            <Send />
            {"Create invitation"}
          </LoadingButton>
        </div>
      </form>
    </DialogContent>
  )
}
