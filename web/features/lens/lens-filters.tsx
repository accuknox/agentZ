"use client"

import { AgentAvatar } from "@/components/interior/agent-presence"
import * as React from "react"
import { useSelectResource } from "@/components/page-selection"
import { ChevronDown, CircleAlert, MessageSquareIcon } from "lucide-react"
import { useRouter } from "@bprogress/next/app"
import { usePathname, useSearchParams } from "next/navigation"
import { useDateRangeLabel } from "@/features/preferences/use-local-time"
import { UserAvatar } from "@/components/ui/avatar"
import { DateRangePicker } from "@/components/ui/calendar"
import { Button } from "@/components/ui/button"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Alert, AlertDescription } from "@/components/ui/alert"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { browserCall } from "@/lib/gateway/call"
import type { TraceSessionFilterItem } from "@/data/types"
import { dayjs } from "@/lib/format"
import { selectionURL } from "@/lib/page-selection"
import { listAppSessions, type Agent, type LensApp } from "@/lib/gateway/client"
import { LensSourceIcon, MemberAppOptions, memberAppValue } from "@/components/lens-source-options"
import { dateField, fields, frame, secondaryField, subjectField } from "./lens-filters-skeleton"

type LensFiltersProps = {
  agents: Agent[]
  apps?: LensApp[]
  selectedAppClientID?: string
  selectedUserID?: string
  defaultApp?: LensApp
  from: string
  selectedAgentName?: string
  selectedSessionId?: string
  sessions?: TraceSessionFilterItem[]
  sessionNextPageToken?: string
  workspaceId: string
  to: string
}

export function LensFilters({
  agents,
  apps: appOptions,
  selectedAppClientID,
  selectedUserID,
  defaultApp,
  from,
  selectedAgentName,
  selectedSessionId,
  sessions,
  sessionNextPageToken,
  workspaceId,
  to,
}: LensFiltersProps) {
  const { select, pending: selectionPending } = useSelectResource()
  const router = useRouter()
  const pathname = usePathname()
  const searchParams = useSearchParams()
  const [pending, startTransition] = React.useTransition()
  const apps = appOptions ?? []
  const ordinaryApps = apps.filter((app) => !app.agent_kind)
  const selectedApp = apps.find(
    (app) =>
      app.client_id === selectedAppClientID && (app.agent_kind || app.user?.id === selectedUserID)
  )
  let selectedSubject = ordinaryApps.length > 0 ? "external-apps" : ""
  if (selectedAgentName) selectedSubject = `agent:${selectedAgentName}`
  if (selectedApp?.agent_kind) selectedSubject = `external-agent:${selectedApp.client_id}`
  const disabled = pending || selectionPending

  const dateRangeLabel = useDateRangeLabel(from, to)

  function updateDate(values: Record<string, string | undefined>) {
    const params = new URLSearchParams(searchParams)
    for (const [key, value] of Object.entries(values)) {
      if (value) params.set(key, value)
      else params.delete(key)
    }
    const href = selectionURL(
      pathname,
      params,
      {
        agent_name: selectedAgentName,
        app_client_id: selectedAppClientID,
        user_id: selectedUserID,
        session_id: selectedSessionId,
      },
      true
    )
    startTransition(() => {
      router.replace(href)
    })
  }

  return (
    <div data-pending={disabled} className={frame}>
      <div className={fields}>
        <LensSubjectPicker
          agents={agents}
          apps={apps}
          ordinaryApps={ordinaryApps}
          selectedAgentName={selectedAgentName}
          selectedApp={selectedApp}
          selectedSubject={selectedSubject}
          disabled={agents.length + apps.length === 0 || disabled}
          onSelect={(value) => {
            if (value === "external-apps") {
              const app = defaultApp ?? ordinaryApps[0]
              if (app) select({ app_client_id: app.client_id, user_id: app.user?.id })
              return
            }
            const agent = agents.find((agent) => `agent:${agent.name}` === value)
            if (agent) {
              select({ agent_name: agent.name })
              return
            }
            const external = apps.find(
              (app) => app.agent_kind && `external-agent:${app.client_id}` === value
            )
            if (external) select({ app_client_id: external.client_id })
          }}
        />
        {selectedSubject === "external-apps" ? (
          <Select
            value={selectedApp ? memberAppValue(selectedApp) : ""}
            onValueChange={(value) => {
              const app = ordinaryApps.find((app) => memberAppValue(app) === value)
              if (app) select({ app_client_id: app.client_id, user_id: app.user?.id })
            }}
            disabled={ordinaryApps.length === 0 || disabled}
          >
            <SelectTrigger aria-label="External app" className={secondaryField}>
              <SelectValue placeholder="External app" className="truncate" />
            </SelectTrigger>
            <SelectContent position="popper">
              <MemberAppOptions apps={ordinaryApps} />
            </SelectContent>
          </Select>
        ) : sessions ? (
          <LensSessionPicker
            key={JSON.stringify([
              workspaceId,
              selectedSubject,
              selectedSessionId,
              sessions,
              sessionNextPageToken,
            ])}
            sessions={sessions}
            selectedSessionId={selectedSessionId}
            disabled={disabled}
            nextPageToken={sessionNextPageToken}
            clientID={selectedApp?.agent_kind ? selectedApp.client_id : undefined}
            workspaceId={workspaceId}
            onSelect={(session_id) =>
              select({
                agent_name: selectedAgentName,
                app_client_id: selectedAppClientID,
                session_id,
              })
            }
          />
        ) : null}
        <DateRangePicker
          label={dateRangeLabel}
          className={dateField}
          onSelect={(range) =>
            updateDate({ from: range.from.toISOString(), to: range.to.toISOString() })
          }
          range={{ from: dayjs(from).toDate(), to: dayjs(to).toDate() }}
        />
      </div>
    </div>
  )
}

function LensSessionPicker({
  sessions,
  selectedSessionId,
  disabled,
  nextPageToken,
  clientID,
  workspaceId,
  onSelect,
}: {
  sessions: TraceSessionFilterItem[]
  selectedSessionId?: string
  disabled: boolean
  nextPageToken?: string
  clientID?: string
  workspaceId: string
  onSelect: (sessionId: string) => void
}) {
  const [open, setOpen] = React.useState(false)
  const [items, setItems] = React.useState(sessions)
  const [next, setNext] = React.useState(nextPageToken)
  const [loading, startTransition] = React.useTransition()
  const [error, setError] = React.useState<string>()
  const observeMore = React.useCallback(
    (target: HTMLDivElement | null) => {
      if (!open || !next || !clientID || loading || error || !target) return
      const observer = new IntersectionObserver((entries) => {
        if (!entries.some((entry) => entry.isIntersecting)) return
        observer.disconnect()
        startTransition(async () => {
          const result = await listAppSessions({
            ...browserCall(workspaceId),
            path: { clientID },
            query: { limit: 50, page_token: next },
          })
          if (result.error) {
            setError(result.error.message)
            return
          }
          setItems((current) => [
            ...current,
            ...result.data.sessions
              .filter((session) => !current.some((item) => item.sessionId === session.session_id))
              .map((session) => ({ sessionId: session.session_id, title: session.session_id })),
          ])
          setNext(result.data.next_page_token)
        })
      })
      observer.observe(target)
      return () => observer.disconnect()
    },
    [open, next, clientID, workspaceId, loading, error]
  )

  return (
    <div className="flex w-full min-w-0 flex-col gap-1 sm:w-72">
      <Select
        open={open}
        onOpenChange={setOpen}
        value={items.length ? (selectedSessionId ?? "") : ""}
        onValueChange={onSelect}
        disabled={disabled || items.length === 0}
      >
        <SelectTrigger
          aria-label="Session"
          aria-invalid={!!error}
          className="h-8 w-full min-w-0 rounded-md"
        >
          <SelectValue
            placeholder={
              <>
                <MessageSquareIcon aria-hidden="true" />
                Session
              </>
            }
            className="min-w-0 truncate"
          />
        </SelectTrigger>
        <SelectContent position="popper" aria-busy={loading}>
          <SelectGroup>
            {items.map((session, index) => (
              <SelectItem
                key={session.sessionId}
                value={session.sessionId}
                ref={index === items.length - 1 ? observeMore : undefined}
              >
                <MessageSquareIcon aria-hidden="true" />
                <span className="min-w-0 flex-1 truncate" title={session.sessionId}>
                  {session.title}
                </span>
              </SelectItem>
            ))}
          </SelectGroup>
          {loading ? (
            <div role="status" className="px-2 py-1 text-xs text-muted-foreground">
              Loading sessions...
            </div>
          ) : null}
        </SelectContent>
      </Select>
      {error ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>
            {error}
            <Button variant="link" size="sm" onClick={() => setError(undefined)}>
              Retry
            </Button>
          </AlertDescription>
        </Alert>
      ) : null}
    </div>
  )
}

function LensSubjectPicker({
  agents,
  apps,
  ordinaryApps,
  selectedAgentName,
  selectedApp,
  selectedSubject,
  disabled,
  onSelect,
}: {
  agents: Agent[]
  apps: LensApp[]
  ordinaryApps: LensApp[]
  selectedAgentName?: string
  selectedApp?: LensApp
  selectedSubject: string
  disabled: boolean
  onSelect: (value: string) => void
}) {
  const [open, setOpen] = React.useState(false)
  const selectedAgent = agents.find((agent) => agent.name === selectedAgentName)
  const externalAgents = apps.filter((app) => app.agent_kind)
  const memberName = (user: LensApp["user"]) => user?.name || user?.email || "Unknown user"
  const externalGroups = Map.groupBy(
    externalAgents.toSorted(
      (a, b) =>
        memberName(a.user).localeCompare(memberName(b.user)) ||
        a.name.localeCompare(b.name) ||
        a.client_id.localeCompare(b.client_id)
    ),
    (app) => app.user?.id ?? ""
  )

  function choose(value: string) {
    setOpen(false)
    if (value !== selectedSubject) onSelect(value)
  }

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          type="button"
          variant="outline"
          role="combobox"
          aria-expanded={open}
          aria-label="Agent or external apps"
          disabled={disabled}
          className={`${subjectField} justify-between gap-2 px-2.5 font-normal`}
        >
          <span className="flex min-w-0 items-center gap-2 truncate">
            {selectedSubject === "external-apps" ? (
              <>
                <LensSourceIcon kind="app" />
                <span className="truncate">External apps</span>
              </>
            ) : selectedAgent ? (
              <>
                <AgentAvatar appearance={selectedAgent.appearance} />
                <span className="truncate">{selectedAgent.name}</span>
              </>
            ) : selectedApp?.agent_kind ? (
              <>
                <LensSourceIcon kind={selectedApp.agent_kind} />
                <span className="truncate">{selectedApp.name}</span>
              </>
            ) : (
              <span className="text-muted-foreground">Agent or external apps</span>
            )}
          </span>
          <ChevronDown aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-(--radix-popover-trigger-width) min-w-64 p-0">
        <Command label="Agent or external apps">
          <CommandInput placeholder="Search agents…" />
          <CommandList>
            <CommandEmpty>No matching agents</CommandEmpty>
            {ordinaryApps.length > 0 || agents.length > 0 ? (
              <CommandGroup>
                {ordinaryApps.length > 0 ? (
                  <CommandItem
                    value="external-apps"
                    keywords={["External apps"]}
                    data-checked={selectedSubject === "external-apps"}
                    onSelect={() => choose("external-apps")}
                  >
                    <LensSourceIcon kind="app" />
                    <span className="truncate">External apps</span>
                  </CommandItem>
                ) : null}
                {agents.map((agent) => {
                  const value = `agent:${agent.name}`
                  return (
                    <CommandItem
                      key={agent.name}
                      value={value}
                      keywords={[agent.name]}
                      data-checked={selectedSubject === value}
                      onSelect={() => choose(value)}
                    >
                      <AgentAvatar appearance={agent.appearance} />
                      <span className="truncate">{agent.name}</span>
                    </CommandItem>
                  )
                })}
              </CommandGroup>
            ) : null}
            {[...externalGroups].map(([userID, group]) => {
              const owner = memberName(group[0]?.user)
              return (
                <CommandGroup
                  key={userID}
                  heading={
                    <span className="flex items-center gap-2">
                      <UserAvatar {...group[0]?.user} className="ring-1 ring-muted-foreground/20" />
                      <span className="truncate">{owner}</span>
                    </span>
                  }
                >
                  {group.map((app) => {
                    const value = `external-agent:${app.client_id}`
                    const duplicate = group.some(
                      (other) => other.client_id !== app.client_id && other.name === app.name
                    )
                    return (
                      <CommandItem
                        key={value}
                        value={value}
                        keywords={[app.name, owner, app.client_id]}
                        data-checked={selectedSubject === value}
                        onSelect={() => choose(value)}
                        className="pl-4"
                      >
                        <LensSourceIcon kind={app.agent_kind ?? "app"} />
                        <span className="truncate">{app.name}</span>
                        {duplicate ? (
                          <span
                            className="max-w-28 truncate text-xs text-muted-foreground"
                            title={app.client_id}
                          >
                            {app.client_id.slice(-8)}
                          </span>
                        ) : null}
                      </CommandItem>
                    )
                  })}
                </CommandGroup>
              )
            })}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}
