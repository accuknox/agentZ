"use client"

import Link from "next/link"
import { useRouter } from "next/navigation"
import {
  AppWindow,
  Building2,
  ChevronsUpDown,
  KeyRound,
  LogOut,
  Monitor,
  SlidersHorizontal,
  User2,
} from "lucide-react"
import { useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { chatCache } from "@/components/blocks/chat/cache"
import { resolveOrganizationDestinationAction } from "@/app/(scoped)/orgs/actions"
import { useScopeTransition } from "@/components/scope-transition"
import { authClient } from "@/lib/auth-client"
import type { OrganizationSummary } from "@/data/organizations"
import {
  Avatar,
  AvatarFallback,
  AvatarImage,
  initialsFromLabel,
  OrganizationAvatar,
} from "@/components/ui/avatar"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Spinner } from "@/components/ui/spinner"
import {
  SidebarGroup,
  SidebarGroupLabel,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  useSidebar,
} from "@/components/ui/sidebar"
import { SidebarNavigationLink } from "./navigation-link"

const personalDestinations = [
  { href: "/settings/account", label: "Account", icon: User2 },
  { href: "/settings/api-keys", label: "API keys", icon: KeyRound },
  { href: "/settings/sessions", label: "Sessions", icon: Monitor },
  { href: "/settings/applications", label: "Connected applications", icon: AppWindow },
  { href: "/settings/preferences", label: "Preferences", icon: SlidersHorizontal },
] as const

export function SettingsNavigation() {
  return (
    <SidebarGroup className="px-2 py-2">
      <SidebarGroupLabel>Personal</SidebarGroupLabel>
      <SidebarMenu>
        {personalDestinations.map(({ href, icon: Icon, label }) => (
          <SidebarMenuItem key={href}>
            <SidebarNavigationLink href={href} label={label}>
              <Icon aria-hidden="true" />
            </SidebarNavigationLink>
          </SidebarMenuItem>
        ))}
      </SidebarMenu>
    </SidebarGroup>
  )
}

export function NavUser({
  activeOrganizationId,
  organizations,
  showPersonalLinks,
  user,
}: {
  activeOrganizationId?: string | null
  organizations: OrganizationSummary[]
  showPersonalLinks: boolean
  user: {
    email?: string | null
    name: string
    image?: string | null
  }
}) {
  const router = useRouter()
  const queryClient = useQueryClient()
  const { isMobile, setOpenMobile } = useSidebar()
  const { isPending: isSwitching, navigate } = useScopeTransition()
  const [isSigningOut, setIsSigningOut] = useState(false)
  const initials = initialsFromLabel(user.name)
  const duplicateNames = new Set(
    organizations
      .map(({ name }) => name)
      .filter((name, index, names) => names.indexOf(name) !== index)
  )

  async function handleSignOut() {
    if (isSigningOut) return

    setIsSigningOut(true)
    const { error } = await authClient.signOut({
      fetchOptions: {
        onSuccess: async () => {
          await queryClient.cancelQueries()
          queryClient.clear()
          void chatCache.clear()
          router.push("/signin")
          router.refresh()
        },
      },
    })
    if (error) {
      setIsSigningOut(false)
    }
  }

  return (
    <SidebarMenu>
      <SidebarMenuItem>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <SidebarMenuButton aria-label={`Open user menu for ${user.name}`} size="lg">
              <Avatar className="size-8 rounded-lg">
                <AvatarImage src={user.image ?? undefined} alt={user.name} />
                <AvatarFallback className="rounded-lg bg-transparent">{initials}</AvatarFallback>
              </Avatar>
              <span className="truncate">{user.name}</span>
              <ChevronsUpDown className="ml-auto size-4" />
            </SidebarMenuButton>
          </DropdownMenuTrigger>
          <DropdownMenuContent
            aria-label="User menu"
            className="w-72 max-w-[calc(100vw-2rem)] rounded-lg"
            side={isMobile ? "bottom" : "right"}
            align="end"
            sideOffset={4}
          >
            <DropdownMenuLabel className="p-0 font-normal">
              <div className="flex items-center gap-2 px-1 py-1.5 text-left text-sm">
                <Avatar className="size-8 rounded-lg">
                  <AvatarImage src={user.image ?? undefined} alt={user.name} />
                  <AvatarFallback className="rounded-lg bg-transparent">{initials}</AvatarFallback>
                </Avatar>
                <div className="grid min-w-0 flex-1 text-left text-sm leading-tight">
                  <span className="truncate font-medium">{user.name}</span>
                  {user.email ? (
                    <span className="truncate text-xs text-muted-foreground">{user.email}</span>
                  ) : null}
                </div>
              </div>
            </DropdownMenuLabel>
            {organizations.length > 0 ? (
              <>
                <DropdownMenuSeparator />
                <DropdownMenuLabel className="flex items-center gap-1.5">
                  {isSwitching ? <Spinner className="size-3" /> : <Building2 className="size-3" />}
                  Organizations
                </DropdownMenuLabel>
                <DropdownMenuRadioGroup
                  value={activeOrganizationId ?? ""}
                  onValueChange={(organizationId) => {
                    if (organizationId === activeOrganizationId) {
                      return
                    }

                    if (isMobile) {
                      setOpenMobile(false)
                    }
                    navigate(resolveOrganizationDestinationAction(organizationId))
                  }}
                >
                  {organizations.map((organization) => (
                    <DropdownMenuRadioItem
                      aria-label={`${organization.name} (${organization.slug})`}
                      data-organization-id={organization.id}
                      disabled={isSwitching}
                      className="cursor-pointer"
                      key={organization.id}
                      textValue={`${organization.name} ${organization.slug}`}
                      value={organization.id}
                    >
                      <OrganizationAvatar
                        className="size-5"
                        logo={organization.logo}
                        name={organization.name}
                      />
                      <span className="grid min-w-0 flex-1 text-left leading-tight">
                        <span className="truncate font-medium" title={organization.name}>
                          {organization.name}
                        </span>
                        {duplicateNames.has(organization.name) ? (
                          <span className="truncate text-xs text-muted-foreground">
                            {organization.slug}
                          </span>
                        ) : null}
                      </span>
                    </DropdownMenuRadioItem>
                  ))}
                </DropdownMenuRadioGroup>
              </>
            ) : null}
            {showPersonalLinks ? (
              <>
                <DropdownMenuSeparator />
                <DropdownMenuGroup
                  onClick={() => {
                    if (isMobile) {
                      setOpenMobile(false)
                    }
                  }}
                >
                  {personalDestinations.map(({ href, icon: Icon, label }) => (
                    <DropdownMenuItem asChild key={href}>
                      <Link href={href}>
                        <Icon />
                        {label}
                      </Link>
                    </DropdownMenuItem>
                  ))}
                </DropdownMenuGroup>
              </>
            ) : null}
            <DropdownMenuSeparator />
            <DropdownMenuItem
              variant="destructive"
              disabled={isSigningOut}
              aria-busy={isSigningOut}
              onSelect={(event) => {
                event.preventDefault()
                void handleSignOut()
              }}
            >
              {isSigningOut ? <Spinner /> : <LogOut />}
              {isSigningOut ? "Logging out..." : "Log out"}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </SidebarMenuItem>
    </SidebarMenu>
  )
}
