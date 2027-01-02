"use client"

import { workspacePlacement } from "@/features/workspaces/placement"
import { resolveOrganizationDestinationAction } from "@/features/organizations/actions"
import type { OrganizationSummary } from "@/data/organizations"
import type { Route } from "next"
import dynamic from "next/dynamic"
import Link from "next/link"
import { useState } from "react"
import { Building2, ChevronsUpDown, Plus } from "lucide-react"
import { resolveWorkspaceDestinationAction } from "@/features/workspaces/actions"
import { useScopeTransition } from "@/components/scope-transition"
import { Avatar, AvatarFallback, OrganizationAvatar } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import {
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  useSidebar,
} from "@/components/ui/sidebar"
import type { SidebarScope } from "./sidebar"

// The searchable list only shows once the popover opens, so it loads on intent instead of with
// every page.
const loadWorkspaceList = () => import("./workspace-list")
const WorkspaceList = dynamic(() => loadWorkspaceList().then((m) => m.WorkspaceList), {
  loading: () => null,
})

export function WorkspaceSwitcher({
  scope,
  organizations,
  activeOrganizationId,
}: {
  scope: SidebarScope
  organizations: OrganizationSummary[]
  activeOrganizationId?: string | null
}) {
  const { isMobile, setOpenMobile } = useSidebar()
  const { isPending, navigate } = useScopeTransition()
  const [open, setOpen] = useState(false)
  const [selected, setSelected] = useState("")

  const organization =
    "organization" in scope
      ? scope.organization
      : organizations.find((org) => org.id === activeOrganizationId)
  const scoped = scope.kind === "organization" || scope.kind === "workspace"
  if (organization || organizations.length) {
    const active = scope.kind === "workspace" ? scope.workspace : undefined
    const label = active?.name ?? organization?.name ?? "Organizations"
    let detail = "Organization"
    if (active) detail = `${organization?.name} · ${workspacePlacement(active)}`
    if (scope.kind === "no-access") detail = "No workspace access"
    const close = () => {
      setOpen(false)
      if (isMobile) {
        setOpenMobile(false)
      }
    }
    const organizationEntry = scoped ? (
      <>
        <OrganizationAvatar
          className="size-7"
          logo={scope.organization.logo}
          name={scope.organization.name}
        />
        <span className="min-w-0">
          <span className="block truncate text-sm font-medium" title={scope.organization.name}>
            {scope.organization.name}
          </span>
          <span className="block text-xs text-muted-foreground">Organization</span>
        </span>
      </>
    ) : null

    return (
      <SidebarMenu>
        <SidebarMenuItem data-tour="workspace">
          <Popover
            onOpenChange={(nextOpen) => {
              setOpen(nextOpen)
              if (nextOpen) {
                setSelected(active?.id ?? (organization ? `organization:${organization.id}` : ""))
              }
            }}
            open={open}
          >
            <PopoverTrigger asChild>
              <SidebarMenuButton
                onFocus={loadWorkspaceList}
                onPointerEnter={loadWorkspaceList}
                className="h-9 sidebar-collapsed:justify-center sidebar-collapsed:p-0!"
                tooltip={label}
              >
                <span aria-hidden="true" className="contents">
                  <OrganizationAvatar
                    className="size-7"
                    logo={organization?.logo ?? null}
                    name={organization?.name ?? "Organizations"}
                  />
                </span>
                <span className="grid min-w-0 flex-1 text-left text-sm leading-tight sidebar-collapsed:sr-only">
                  <span className="truncate font-medium" title={label}>
                    {label}
                  </span>
                  <span className="truncate text-xs text-muted-foreground">{detail}</span>
                  <span className="sr-only">
                    {scoped ? "Choose workspace or organization" : "Choose organization"}
                  </span>
                </span>
                <ChevronsUpDown aria-hidden="true" className="ml-auto sidebar-collapsed:hidden" />
              </SidebarMenuButton>
            </PopoverTrigger>
            <PopoverContent
              align="start"
              className="max-h-(--radix-popover-content-available-height) w-80 max-w-[calc(100vw-2rem)] gap-0 overflow-y-auto rounded-xl p-0"
              sideOffset={8}
            >
              {scoped && scope.canEnterOrganization ? (
                <button
                  aria-current={scope.kind === "organization" ? "page" : undefined}
                  className="mx-1 mt-1 flex w-[calc(100%-0.5rem)] min-w-0 items-center gap-2.5 rounded-lg px-2 py-2 text-left outline-none hover:bg-muted/60 focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background disabled:cursor-not-allowed disabled:opacity-50 aria-[current=page]:bg-muted/60"
                  disabled={isPending}
                  onClick={() => {
                    close()
                    if (scope.kind === "workspace") {
                      navigate(`/orgs/${scope.organization.slug}/workspaces` as Route)
                    }
                  }}
                  type="button"
                >
                  {organizationEntry}
                </button>
              ) : (
                scoped && (
                  <div className="mx-1 mt-1 flex w-[calc(100%-0.5rem)] min-w-0 items-center gap-2.5 rounded-lg px-2 py-2 text-left">
                    {organizationEntry}
                  </div>
                )
              )}
              <WorkspaceList
                workspaces={scoped ? scope.workspaces : []}
                organizations={scoped && organizations.length < 2 ? [] : organizations}
                organizationId={"organization" in scope ? scope.organization.id : undefined}
                onOrganization={(id) => {
                  close()
                  navigate(resolveOrganizationDestinationAction(id))
                }}
                activeId={active?.id}
                disabled={isPending}
                selected={selected}
                onSelectedChange={setSelected}
                onOpen={(workspace) => {
                  if (!scoped) return
                  close()
                  navigate(
                    resolveWorkspaceDestinationAction(scope.organization.slug, workspace.slug)
                  )
                }}
              />
              {scoped && scope.canCreateWorkspace ? (
                <div className="border-t border-border/60 p-1">
                  <Button asChild className="h-9 w-full justify-start gap-2.5 px-2" variant="ghost">
                    <Link
                      href={`/orgs/${scope.organization.slug}/workspaces/new` as Route}
                      onClick={close}
                    >
                      <Plus aria-hidden="true" className="size-4 text-muted-foreground" />
                      Create workspace
                    </Link>
                  </Button>
                </div>
              ) : null}
            </PopoverContent>
          </Popover>
        </SidebarMenuItem>
      </SidebarMenu>
    )
  }

  return (
    <SidebarMenu>
      <SidebarMenuItem>
        <SidebarMenuButton asChild size="lg" tooltip="No organization">
          <Link href="/">
            <Avatar aria-hidden="true">
              <AvatarFallback>
                <Building2 className="size-5!">
                  <path d="M2 2l20 20" className="stroke-muted" strokeWidth={5} />
                  <path d="M2 2l20 20" />
                </Building2>
              </AvatarFallback>
            </Avatar>
            <span className="font-medium sidebar-collapsed:sr-only">No organization</span>
          </Link>
        </SidebarMenuButton>
      </SidebarMenuItem>
    </SidebarMenu>
  )
}
