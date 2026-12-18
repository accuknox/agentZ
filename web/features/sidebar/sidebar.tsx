import Link from "next/link"
import { Suspense } from "react"
import {
  Activity,
  ArrowLeft,
  Box,
  Building2,
  Cable,
  CircleUserRound,
  CloudCog,
  KeyRound,
  ScrollText,
  Settings2,
  ShieldCheck,
  BrickWallShield,
  UserRoundCheck,
  UsersRound,
} from "lucide-react"
import { ProductTour } from "@/features/tour/product-tour"
import { NavSessions } from "./nav-sessions"
import { NavSessionsSkeleton } from "./session-skeleton"
import { WorkspaceNavigation } from "./workspace-navigation"
import { SidebarNavigationLink } from "./navigation-link"
import { NavUser, SettingsNavigation } from "./user"
import { WorkspaceSwitcher } from "./workspace-switcher"
import { SidebarLinks } from "./links"
import { getEnv } from "@/lib/env"
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarHeader,
  SidebarRail,
  SidebarGroupLabel,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
} from "@/components/ui/sidebar"
import { listAllAgentsCachedQuery } from "@/data/agent.queries"
import type { OrganizationSummary } from "@/data/organizations"
import type { ListAgentActionResponse, WorkspacePath } from "@/data/types"
import {
  type ResourceCapabilities,
  type Workspace,
  getChatSessionPreference,
  listChatSessions,
} from "@/lib/gateway/client"
import { resourceLabels } from "@/lib/resource-labels"

import { serverCall } from "@/data/gateway"
import { currentGatewayAuthContext } from "@/lib/gateway/auth"
import { RequestError } from "@/components/request-error"
import { Skeleton } from "@/components/ui/skeleton"

type WorkspaceNavigationScope = {
  canCreateWorkspace: boolean
  canEnterOrganization: boolean
  organization: OrganizationSummary
  workspaces: Workspace[]
}

export type SidebarScope =
  | { kind: "account" }
  | { kind: "settings"; hasAppDestination: boolean }
  | { kind: "no-access"; organization: OrganizationSummary }
  | ({
      kind: "organization"
      mcpConnectionCapabilities: ResourceCapabilities
      inferenceProviderCapabilities: ResourceCapabilities
      guardrailPolicyCapabilities: ResourceCapabilities
      guardrailConnectionCapabilities: ResourceCapabilities
      guardrailEventCapabilities: ResourceCapabilities
      sandboxCapabilities: ResourceCapabilities
      skillCapabilities: ResourceCapabilities
    } & WorkspaceNavigationScope)
  | ({ kind: "workspace"; workspace: Workspace } & WorkspaceNavigationScope)

type AppSidebarProps = React.ComponentProps<typeof Sidebar> & {
  user?: {
    email?: string | null
    image?: string | null
    name: string
  }
  activeOrganizationId?: string | null
  organizations?: OrganizationSummary[]
  scope: SidebarScope
  showTourButton?: boolean
}

export function AppSidebar(props: AppSidebarProps) {
  const {
    activeOrganizationId,
    organizations = [],
    scope,
    showTourButton = false,
    user,
    ...sidebarProps
  } = props

  const switcher = (
    <WorkspaceSwitcher
      scope={scope}
      organizations={organizations}
      activeOrganizationId={activeOrganizationId}
    />
  )
  const userMenu = user ? (
    <NavUser showPersonalLinks={scope.kind !== "settings"} user={user} />
  ) : null

  if (scope.kind === "workspace" && scope.workspace.state === "ready") {
    return (
      <Sidebar data-app-sidebar {...sidebarProps}>
        <Suspense
          fallback={
            <WorkspaceSidebarSkeleton
              switcher={switcher}
              scope={scope}
              showTourButton={showTourButton}
              userMenu={userMenu}
            />
          }
        >
          <WorkspaceSidebar
            switcher={switcher}
            scope={scope}
            showTourButton={showTourButton}
            userMenu={userMenu}
          />
        </Suspense>
        <SidebarRail />
      </Sidebar>
    )
  }

  return (
    <Sidebar data-app-sidebar data-sidebar-scope="compact" {...sidebarProps}>
      <SidebarHeader className="min-h-(--workspace-topbar-height) flex-row items-center p-2">
        {scope.kind === "settings" && scope.hasAppDestination ? (
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton
                asChild
                className="sidebar-collapsed:justify-center"
                size="lg"
                tooltip="Back to top"
              >
                <Link aria-label="Back to top" href="/">
                  <ArrowLeft aria-hidden="true" />
                  <span className="sidebar-collapsed:hidden">Back to top</span>
                </Link>
              </SidebarMenuButton>
            </SidebarMenuItem>
          </SidebarMenu>
        ) : (
          switcher
        )}
        <SidebarLinks showEnterpriseUpgrade={getEnv().ENABLE_ENTERPRISE_UPGRADE} />
      </SidebarHeader>
      <SidebarContent className="gap-0">
        {scope.kind === "settings" ? (
          <>
            {scope.hasAppDestination && organizations.length > 1 ? (
              <SidebarGroup>{switcher}</SidebarGroup>
            ) : null}
            <SettingsNavigation />
          </>
        ) : null}
        {scope.kind === "organization" ? (
          <OrganizationNavigation
            canEnterOrganization={scope.canEnterOrganization}
            mcpConnectionCapabilities={scope.mcpConnectionCapabilities}
            inferenceProviderCapabilities={scope.inferenceProviderCapabilities}
            guardrailPolicyCapabilities={scope.guardrailPolicyCapabilities}
            guardrailConnectionCapabilities={scope.guardrailConnectionCapabilities}
            guardrailEventCapabilities={scope.guardrailEventCapabilities}
            organization={scope.organization}
            skillCapabilities={scope.skillCapabilities}
            sandboxCapabilities={scope.sandboxCapabilities}
          />
        ) : null}
      </SidebarContent>
      {user ? (
        <SidebarFooter className="border-t p-2">
          {showTourButton && scope.kind === "organization" ? (
            <SidebarMenu className="hidden md:block">
              <SidebarMenuItem>
                <ProductTour scope={scope.kind} />
              </SidebarMenuItem>
            </SidebarMenu>
          ) : null}
          {userMenu}
        </SidebarFooter>
      ) : null}
      <SidebarRail />
    </Sidebar>
  )
}

/** Holds the app sidebar's frame while its scope resolves. */
export function AppSidebarSkeleton({
  scope,
}: {
  scope: "settings" | "organization" | "workspace"
}) {
  return (
    <Sidebar
      aria-busy="true"
      data-app-sidebar
      data-sidebar-scope={scope === "workspace" ? undefined : "compact"}
    >
      <SidebarHeader className="min-h-(--workspace-topbar-height) flex-row items-center p-2">
        {scope === "settings" ? (
          <div className="flex h-12 flex-1 items-center gap-2 px-2">
            <Skeleton className="size-8 shrink-0 rounded-md bg-sidebar-border" />
            <Skeleton className="h-4 w-28 bg-sidebar-border sidebar-collapsed:hidden" />
          </div>
        ) : (
          <div className="flex h-9 flex-1 items-center gap-2 px-2">
            <Skeleton className="size-7 shrink-0 rounded-md bg-sidebar-border" />
            <div className="grid min-w-0 flex-1 gap-1 sidebar-collapsed:hidden">
              <Skeleton className="h-3.5 w-24 bg-sidebar-border" />
              <Skeleton className="h-3 w-16 bg-sidebar-border" />
            </div>
          </div>
        )}
      </SidebarHeader>
      <SidebarContent className="overflow-hidden">
        <SidebarGroup className="px-2 py-2">
          <SidebarMenu>
            {Array.from({ length: 6 }, (_, index) => (
              <SidebarMenuItem key={index} className="flex h-8 items-center gap-2 px-2">
                <Skeleton className="size-4 shrink-0 rounded-sm bg-sidebar-border" />
                <Skeleton className="h-4 w-24 bg-sidebar-border sidebar-collapsed:hidden" />
              </SidebarMenuItem>
            ))}
          </SidebarMenu>
        </SidebarGroup>
      </SidebarContent>
      <SidebarFooter className="border-t p-2">
        {scope === "settings" ? null : (
          <div className="hidden h-8 items-center gap-2 px-2 md:flex">
            <Skeleton className="size-4 shrink-0 bg-sidebar-border" />
            <Skeleton className="h-4 w-24 bg-sidebar-border sidebar-collapsed:hidden" />
          </div>
        )}
        <div className="flex h-12 items-center gap-2 px-2">
          <Skeleton className="size-8 shrink-0 rounded-lg bg-sidebar-border" />
          <Skeleton className="h-4 w-24 bg-sidebar-border sidebar-collapsed:hidden" />
        </div>
      </SidebarFooter>
      <SidebarRail />
    </Sidebar>
  )
}

/** Holds the workspace sidebar's frame while agent-dependent navigation resolves. */
function WorkspaceSidebarSkeleton(props: WorkspaceSidebarProps) {
  const { scope, userMenu } = props

  return (
    <>
      <SidebarHeader className="min-h-(--workspace-topbar-height) flex-row items-center p-2">
        {props.switcher}
        <SidebarLinks showEnterpriseUpgrade={getEnv().ENABLE_ENTERPRISE_UPGRADE} />
      </SidebarHeader>
      <SidebarContent
        aria-busy="true"
        className="overflow-x-hidden overflow-y-hidden sidebar-collapsed:overflow-y-auto"
      >
        <div className="shrink-0">
          <SidebarGroup className="px-2 py-2">
            <SidebarMenu>
              {Array.from({ length: 5 }, (_, index) => (
                <SidebarMenuItem key={index} className="flex h-8 items-center gap-2 px-2">
                  <Skeleton className="size-4 shrink-0 rounded-sm bg-sidebar-border" />
                  <Skeleton className="h-4 w-24 bg-sidebar-border sidebar-collapsed:hidden" />
                </SidebarMenuItem>
              ))}
            </SidebarMenu>
          </SidebarGroup>
        </div>
        <SidebarGroup className="min-h-0 flex-1 px-0 py-1 sidebar-collapsed:hidden">
          <NavSessionsSkeleton groupBy="none" coding={scope.workspace.type === "coding"} />
        </SidebarGroup>
      </SidebarContent>
      {userMenu ? (
        <SidebarFooter className="border-t p-2">
          {props.showTourButton ? (
            <div className="hidden h-8 items-center gap-2 px-2 md:flex">
              <Skeleton className="size-4 shrink-0 bg-sidebar-border" />
              <Skeleton className="h-4 w-24 bg-sidebar-border sidebar-collapsed:hidden" />
            </div>
          ) : null}
          {userMenu}
        </SidebarFooter>
      ) : null}
    </>
  )
}

type WorkspaceSidebarProps = {
  switcher: React.ReactNode
  scope: Extract<SidebarScope, { kind: "workspace" }>
  showTourButton: boolean
  userMenu: React.ReactNode
}

async function WorkspaceSidebar(props: WorkspaceSidebarProps) {
  const { scope, showTourButton, userMenu } = props

  const { organization, workspace } = scope
  const workspacePath: WorkspacePath = `/orgs/${organization.slug}/workspaces/${workspace.slug}`
  const agents = await listAllAgentsCachedQuery(workspace.id)
  const showAgents = workspace.capabilities.agents.author || (agents.agents?.length ?? 0) > 0
  const showSecrets =
    agents.agents?.some(
      (agent) =>
        agent.capabilities.read_secrets ||
        agent.capabilities.write_secrets ||
        agent.capabilities.delete_secrets
    ) ?? false
  const showWorkflows =
    workspace.type !== "coding" && (agents.agents?.some((agent) => agent.capabilities.use) ?? false)
  let chatSessions: React.JSX.Element | null = null
  if (showAgents || agents.error) {
    chatSessions = (
      <SidebarGroup className="min-h-0 flex-1 px-0 py-1 sidebar-collapsed:hidden">
        <Suspense
          fallback={<NavSessionsSkeleton groupBy="none" coding={workspace.type === "coding"} />}
        >
          <WorkspaceChatSessions
            agents={agents}
            workspaceId={workspace.id}
            workspaceType={workspace.type}
            workspacePath={workspacePath}
          />
        </Suspense>
      </SidebarGroup>
    )
  }

  return (
    <WorkspaceNavigation
      switcher={props.switcher}
      headerActions={<SidebarLinks showEnterpriseUpgrade={getEnv().ENABLE_ENTERPRISE_UPGRADE} />}
      scope={scope}
      showAgents={showAgents}
      showSecrets={showSecrets}
      showTourButton={showTourButton}
      showWorkflows={showWorkflows}
      userMenu={userMenu}
    >
      {chatSessions}
    </WorkspaceNavigation>
  )
}

type WorkspaceChatSessionsProps = {
  agents: ListAgentActionResponse
  workspaceType: Workspace["type"]
  workspaceId: string
  workspacePath: WorkspacePath
}

async function WorkspaceChatSessions(props: WorkspaceChatSessionsProps) {
  const { agents, workspaceId, workspaceType, workspacePath } = props
  if (agents.error) {
    return (
      <RequestError compact className="p-3" title="Could not load agents" error={agents.error} />
    )
  }
  const preference = await getChatSessionPreference(serverCall(workspaceId))
  if (preference.error) {
    return (
      <RequestError
        compact
        className="p-3"
        title="Could not load chat preferences"
        error={preference.error}
      />
    )
  }
  const preferences = preference.data

  const query = {
    agent_name: preferences.agent_name ?? undefined,
    include_workflow_runs: preferences.include_workflow_runs,
    limit: 10,
    participant_user_id:
      preferences.participant_user_ids.length > 0 ? preferences.participant_user_ids : undefined,
  }
  const [sessions, pinned, actor] = await Promise.all([
    listChatSessions({
      ...serverCall(workspaceId),
      query: {
        ...query,
        group_by: preferences.group_by,
        time_zone: preferences.group_by === "date" ? "UTC" : undefined,
      },
    }),
    listChatSessions({
      ...serverCall(workspaceId),
      query: { ...query, shelf: "pinned", group_by: "none", include_filter_options: false },
    }),
    currentGatewayAuthContext(),
  ])
  if (sessions.error) {
    return (
      <RequestError
        compact
        className="p-3"
        title="Could not load conversations"
        error={sessions.error}
      />
    )
  }

  return (
    <NavSessions
      userId={actor.userId}
      agents={agents}
      initialPreferences={preferences}
      initialSessions={sessions.data}
      initialPinnedSessions={pinned.data}
      workspaceType={workspaceType}
      workspaceId={workspaceId}
      workspacePath={workspacePath}
    />
  )
}

type OrganizationNavigationProps = {
  canEnterOrganization: boolean
  mcpConnectionCapabilities: ResourceCapabilities
  inferenceProviderCapabilities: ResourceCapabilities
  guardrailPolicyCapabilities: ResourceCapabilities
  guardrailConnectionCapabilities: ResourceCapabilities
  guardrailEventCapabilities: ResourceCapabilities
  organization: OrganizationSummary
  skillCapabilities: ResourceCapabilities
  sandboxCapabilities: ResourceCapabilities
}

function OrganizationNavigation(props: OrganizationNavigationProps) {
  const {
    guardrailPolicyCapabilities,
    guardrailConnectionCapabilities,
    guardrailEventCapabilities,
    canEnterOrganization,
    mcpConnectionCapabilities,
    inferenceProviderCapabilities,
    organization,
    skillCapabilities,
    sandboxCapabilities,
  } = props

  const root = `/orgs/${organization.slug}` as const
  const canReadGuardrails =
    guardrailPolicyCapabilities.read ||
    guardrailConnectionCapabilities.read ||
    guardrailEventCapabilities.read
  let guardrailsView = "events"
  if (guardrailConnectionCapabilities.read) guardrailsView = "providers"
  if (guardrailPolicyCapabilities.read) guardrailsView = "policies"
  const hasResources =
    canReadGuardrails ||
    skillCapabilities.read ||
    mcpConnectionCapabilities.read ||
    sandboxCapabilities.read ||
    inferenceProviderCapabilities.read

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-tour="navigation">
      {canEnterOrganization || organization.superadmin ? (
        <SidebarGroup className="px-2 py-2">
          <SidebarGroupLabel>Organization</SidebarGroupLabel>
          <SidebarMenu>
            {canEnterOrganization ? (
              <SidebarMenuItem data-tour="workspaces">
                <SidebarNavigationLink href={`${root}/workspaces`} label="Workspaces">
                  <Building2 aria-hidden="true" />
                </SidebarNavigationLink>
              </SidebarMenuItem>
            ) : null}
            {organization.superadmin ? (
              <>
                <SidebarMenuItem data-tour="users">
                  <SidebarNavigationLink
                    href={`${root}/users/status/active`}
                    label="Users"
                    match={`${root}/users`}
                  >
                    <CircleUserRound aria-hidden="true" />
                  </SidebarNavigationLink>
                </SidebarMenuItem>
                <SidebarMenuItem data-tour="teams">
                  <SidebarNavigationLink href={`${root}/teams`} label="Teams">
                    <UsersRound aria-hidden="true" />
                  </SidebarNavigationLink>
                </SidebarMenuItem>
                <SidebarMenuItem data-tour="roles">
                  <SidebarNavigationLink href={`${root}/roles`} label="Roles">
                    <ShieldCheck aria-hidden="true" />
                  </SidebarNavigationLink>
                </SidebarMenuItem>
              </>
            ) : null}
          </SidebarMenu>
        </SidebarGroup>
      ) : null}
      {hasResources ? (
        <SidebarGroup className="px-2 py-2">
          <SidebarGroupLabel>Resources</SidebarGroupLabel>
          <SidebarMenu>
            {skillCapabilities.read ? (
              <SidebarMenuItem data-tour="skills">
                <SidebarNavigationLink
                  href={`${root}/skills`}
                  label={resourceLabels.skill.collection}
                >
                  <ScrollText aria-hidden="true" />
                </SidebarNavigationLink>
              </SidebarMenuItem>
            ) : null}
            {mcpConnectionCapabilities.read ? (
              <SidebarMenuItem data-tour="mcps">
                <SidebarNavigationLink href={`${root}/mcps`} label={resourceLabels.mcp.collection}>
                  <Cable aria-hidden="true" />
                </SidebarNavigationLink>
              </SidebarMenuItem>
            ) : null}
            {sandboxCapabilities.read ? (
              <SidebarMenuItem data-tour="sandboxes">
                <SidebarNavigationLink href={`${root}/sandboxes`} label="Sandboxes">
                  <Box aria-hidden="true" />
                </SidebarNavigationLink>
              </SidebarMenuItem>
            ) : null}
            {canReadGuardrails ? (
              <SidebarMenuItem>
                <SidebarNavigationLink
                  href={`${root}/guardrails/${guardrailsView}`}
                  label="Guardrails"
                  match={`${root}/guardrails`}
                >
                  <BrickWallShield aria-hidden="true" />
                </SidebarNavigationLink>
              </SidebarMenuItem>
            ) : null}
            {inferenceProviderCapabilities.read ? (
              <SidebarMenuItem data-tour="inference">
                <SidebarNavigationLink
                  href={`${root}/inference/providers`}
                  label={resourceLabels.inference.collection}
                >
                  <CloudCog aria-hidden="true" />
                </SidebarNavigationLink>
              </SidebarMenuItem>
            ) : null}
          </SidebarMenu>
        </SidebarGroup>
      ) : null}
      {organization.superadmin ? (
        <SidebarGroup className="px-2 py-2">
          <SidebarGroupLabel>Administration</SidebarGroupLabel>
          <SidebarMenu>
            <SidebarMenuItem data-tour="social-admission">
              <SidebarNavigationLink href={`${root}/social-admission`} label="Social admission">
                <UserRoundCheck aria-hidden="true" />
              </SidebarNavigationLink>
            </SidebarMenuItem>
            <SidebarMenuItem data-tour="event-trail">
              <SidebarNavigationLink href={`${root}/event-trail`} label="Event trail">
                <Activity aria-hidden="true" />
              </SidebarNavigationLink>
            </SidebarMenuItem>
            <SidebarMenuItem>
              <SidebarNavigationLink href={`${root}/applications`} label="Applications">
                <KeyRound aria-hidden="true" />
              </SidebarNavigationLink>
            </SidebarMenuItem>
            <SidebarMenuItem data-tour="general">
              <SidebarNavigationLink href={`${root}/general`} label="General">
                <Settings2 aria-hidden="true" />
              </SidebarNavigationLink>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarGroup>
      ) : null}
    </div>
  )
}
