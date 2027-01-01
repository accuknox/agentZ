"use client"

import { useState } from "react"
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query"
import { Eraser, Globe, KeyRound, MoreHorizontal, RotateCcw } from "lucide-react"
import {
  listSecrets,
  runBrowser,
  type BrowserRequest,
  type SecretListItem,
} from "@/lib/gateway/client"
import { AdministrationState } from "@/components/administration"
import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"
import { RequestError } from "@/components/request-error"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Skeleton } from "@/components/ui/skeleton"
import type { FormState } from "@/data/types"
import { browserViewer } from "./browser-query"

export type BrowserSitesProps = { workspaceId: string; agentName: string; sessionId: string }

type Change =
  | { operation: "clearSite"; origin: string }
  | { operation: "clearData" }
  | { operation: "resetProfile" }

const label = (origin: string) => origin.replace(/^https:\/\//, "")

async function manageSites(
  { workspaceId, agentName, sessionId }: BrowserSitesProps,
  body: BrowserRequest,
  signal?: AbortSignal
) {
  const { data, error } = await runBrowser({
    path: { agentName, sessionId },
    query: { viewer: browserViewer() },
    body,
    headers: { "X-AgentZ-Workspace-ID": workspaceId },
    signal,
  })
  if (error) return { error }
  return { sites: (data.sites ?? []).toSorted((a, b) => label(a).localeCompare(label(b))) }
}

export function browserSitesQueryOptions({ workspaceId, agentName, sessionId }: BrowserSitesProps) {
  return queryOptions({
    queryKey: ["browserSites", workspaceId, agentName, sessionId],
    queryFn: async ({ signal }) => {
      const { sites, error } = await manageSites(
        { workspaceId, agentName, sessionId },
        { operation: "sites" },
        signal
      )
      if (error) throw new Error(error.message)
      return sites
    },
    retry: false,
  })
}

export function browserLoginsQueryOptions(workspaceId: string, agentName: string) {
  return queryOptions({
    queryKey: ["browserLogins", workspaceId, agentName],
    queryFn: async ({ signal }) => {
      const logins: SecretListItem[] = []
      let page_token: string | undefined
      do {
        const { data } = await listSecrets({
          path: { agentName },
          query: { limit: 200, page_token },
          headers: { "X-AgentZ-Workspace-ID": workspaceId },
          signal,
          throwOnError: true,
        })
        logins.push(...data.items.filter((secret) => secret.type === "login"))
        page_token = data.next_page_token || undefined
      } while (page_token)
      return logins
    },
    retry: false,
  })
}

/** Lists the websites that keep data in an agent's browser profile and clears them. */
export function BrowserSites(props: BrowserSitesProps) {
  const { workspaceId, agentName } = props
  const queryClient = useQueryClient()
  const [change, setChange] = useState<Change>({ operation: "clearData" })
  const [confirming, setConfirming] = useState(false)
  const confirm = (next: Change) => {
    setChange(next)
    setConfirming(true)
  }
  const sitesQuery = browserSitesQueryOptions(props)
  const sites = useQuery(sitesQuery)
  // People without access to Secrets still see and clear site data.
  const logins = useQuery(browserLoginsQueryOptions(workspaceId, agentName))

  async function apply(): Promise<FormState> {
    const { sites, error } = await manageSites(props, change).catch(() => ({
      sites: undefined,
      error: { code: "unavailable", message: "Browser data was not changed. Try again." },
    }))
    if (error) return { error }
    queryClient.setQueryData(sitesQuery.queryKey, sites)
    return { success: true }
  }

  const site = change.operation === "clearSite" ? label(change.origin) : ""
  const dialog = {
    clearSite: {
      title: `Clear ${site}?`,
      description:
        "Removes its cookies and storage, including cookies shared with related subdomains. Saved logins stay assigned.",
      confirmLabel: "Hold to clear",
      success: "Site data cleared",
    },
    clearData: {
      title: "Clear all site data?",
      description: `Removes cookies, storage, cache and history for every site. Settings and saved logins stay. Affects every chat with ${agentName}.`,
      confirmLabel: "Hold to clear",
      success: "Browsing data cleared",
    },
    resetProfile: {
      title: "Reset the browser profile?",
      description: `Starts fresh, without site data, history or settings such as site permissions. Saved logins stay. Affects every chat with ${agentName}.`,
      confirmLabel: "Hold to reset",
      success: "Browser profile reset",
    },
  }[change.operation]

  return (
    <section aria-labelledby="browser-sites" className="flex min-w-0 flex-col">
      <header className="flex h-10 items-center gap-2 px-3">
        <h3 id="browser-sites" className="flex-1 text-sm font-medium">
          Site data
        </h3>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon" className="size-8" aria-label="Browser data">
              <MoreHorizontal />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem
              variant="destructive"
              onSelect={() => confirm({ operation: "clearData" })}
            >
              <Eraser />
              Clear all site data
            </DropdownMenuItem>
            <DropdownMenuItem
              variant="destructive"
              onSelect={() => confirm({ operation: "resetProfile" })}
            >
              <RotateCcw />
              Reset profile
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </header>
      {sites.isPending ? (
        <ul aria-label="Loading site data" className="divide-y border-y">
          {[0, 1, 2].map((row) => (
            <li key={row} className="flex h-12 items-center gap-3 px-3">
              <Skeleton className="size-4 rounded-full" />
              <Skeleton className="h-4 w-1/2" />
            </li>
          ))}
        </ul>
      ) : sites.isError ? (
        <RequestError
          compact
          className="mx-3"
          title="Site data is unavailable"
          description={sites.error.message}
        />
      ) : sites.data.length ? (
        <ul className="divide-y border-y">
          {sites.data.map((origin) => {
            const { hostname } = new URL(origin)
            const assigned = logins.data?.filter((secret) => secret.hosts.includes(hostname)) ?? []
            return (
              <li key={origin} className="flex min-h-12 items-center gap-3 px-3 py-1.5">
                <Globe aria-hidden className="size-4 shrink-0 text-muted-foreground" />
                <div className="min-w-0 flex-1">
                  <p className="truncate text-sm" title={origin}>
                    {label(origin)}
                  </p>
                  {assigned.length ? (
                    <p className="flex min-w-0 items-center gap-1 text-xs text-muted-foreground">
                      <KeyRound aria-hidden className="size-3 shrink-0" />
                      <span className="sr-only">Saved login</span>
                      <span className="truncate font-mono">
                        {assigned.map((secret) => secret.key).join(", ")}
                      </span>
                    </p>
                  ) : null}
                </div>
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8 shrink-0 text-muted-foreground"
                  aria-label={`Clear ${label(origin)}`}
                  title="Clear site data"
                  onClick={() => confirm({ operation: "clearSite", origin })}
                >
                  <Eraser />
                </Button>
              </li>
            )
          })}
        </ul>
      ) : (
        <AdministrationState kind="empty" title="No site data" />
      )}
      <ConfirmDeleteDialog
        open={confirming}
        onOpenChange={setConfirming}
        action={apply}
        {...dialog}
      />
    </section>
  )
}
