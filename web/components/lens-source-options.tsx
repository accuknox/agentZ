"use client"

import { ClaudeAI } from "@/components/brand-logos/claude-ai"
import { Codex } from "@/components/brand-logos/codex"
import { GitHubCopilot } from "@/components/brand-logos/github-copilot"
import { MicrosoftCopilot } from "@/components/brand-logos/microsoft-copilot"
import { OpenAI } from "@/components/brand-logos/openai"
import { AppWindowIcon, BotIcon } from "lucide-react"
import { UserAvatar } from "@/components/ui/avatar"
import { SelectGroup, SelectItem, SelectLabel } from "@/components/ui/select"
import type { LensApp } from "@/lib/gateway/client"

type SourceIconKind = "agent" | "app" | NonNullable<LensApp["agent_kind"]>

export function LensSourceIcon({
  kind,
  className = "size-4 shrink-0",
}: {
  kind: SourceIconKind
  className?: string
}) {
  switch (kind) {
    case "microsoft-copilot-studio":
      return <MicrosoftCopilot aria-hidden="true" className={className} />
    case "agent":
      return <BotIcon aria-hidden="true" className={className} />
    case "claude":
    case "claude-desktop":
      return <ClaudeAI aria-hidden="true" className={className} />
    case "chatgpt-desktop":
      return <OpenAI aria-hidden="true" className={className} />
    case "codex":
      return <Codex aria-hidden="true" className={className} />
    case "github-copilot-cli":
    case "github-copilot-desktop":
      return <GitHubCopilot aria-hidden="true" className={className} />
    case "app":
      return <AppWindowIcon aria-hidden="true" className={className} />
  }
}

export function ExternalAgentOptions({
  apps,
  valuePrefix,
}: {
  apps: LensApp[]
  valuePrefix: "app:" | "external-agent:"
}) {
  return (
    <MemberOptions
      apps={apps.filter((app) => app.agent_kind)}
      label="External agents"
      value={(app) => `${valuePrefix}${app.client_id}`}
    />
  )
}

/** memberAppValue identifies one member's use of a shared app. */
export function memberAppValue(app: LensApp) {
  return `${app.client_id}:${app.user?.id ?? ""}`
}

/** MemberAppOptions lists each member's use of a shared app under that member. */
export function MemberAppOptions({ apps }: { apps: LensApp[] }) {
  return <MemberOptions apps={apps.filter((app) => !app.agent_kind)} value={memberAppValue} />
}

function MemberOptions({
  apps,
  label,
  value,
}: {
  apps: LensApp[]
  label?: string
  value: (app: LensApp) => string
}) {
  const memberName = (user: LensApp["user"]) => user?.name || user?.email || "Unknown user"
  const sorted = apps.toSorted(
    (a, b) =>
      memberName(a.user).localeCompare(memberName(b.user)) ||
      a.name.localeCompare(b.name) ||
      a.client_id.localeCompare(b.client_id)
  )
  const groups = Map.groupBy(sorted, (app) => app.user?.id ?? "")
  if (groups.size === 0) return null
  return (
    <SelectGroup>
      {label ? <SelectLabel>{label}</SelectLabel> : null}
      {[...groups].map(([userID, group]) => (
        <SelectGroup key={userID} className="py-0">
          <SelectLabel className="flex items-center gap-2 py-2">
            <UserAvatar {...group[0]?.user} className="ring-1 ring-muted-foreground/20" />
            <span className="truncate">{memberName(group[0]?.user)}</span>
          </SelectLabel>
          {group.map((app) => (
            <SelectItem key={value(app)} value={value(app)} className="pl-4">
              <LensSourceIcon kind={app.agent_kind ?? "app"} />
              {app.name}
              {group.some(
                (other) => other.client_id !== app.client_id && other.name === app.name
              ) ? (
                <span
                  className="max-w-28 truncate text-xs text-muted-foreground"
                  title={app.client_id}
                >
                  {app.client_id.slice(-8)}
                </span>
              ) : null}
            </SelectItem>
          ))}
        </SelectGroup>
      ))}
    </SelectGroup>
  )
}

export function ExternalAppOptions({
  apps,
  valuePrefix = "",
  label,
}: {
  apps: LensApp[]
  valuePrefix?: "" | "app:"
  label?: string
}) {
  const ordinaryApps = apps.filter((app) => !app.agent_kind)
  if (ordinaryApps.length === 0) return null
  return (
    <SelectGroup>
      {label ? <SelectLabel>{label}</SelectLabel> : null}
      {ordinaryApps.map((app) => (
        <SelectItem key={app.client_id} value={`${valuePrefix}${app.client_id}`}>
          <LensSourceIcon kind="app" />
          {app.name}
          {ordinaryApps.some(
            (other) => other.name === app.name && other.client_id !== app.client_id
          ) ? (
            <span className="max-w-28 truncate text-xs text-muted-foreground" title={app.client_id}>
              {app.client_id.slice(-8)}
            </span>
          ) : null}
        </SelectItem>
      ))}
    </SelectGroup>
  )
}
