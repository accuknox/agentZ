import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarRail,
  SidebarMenu,
  SidebarMenuItem,
} from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"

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
          <div className="flex h-12 flex-1 items-center gap-2 px-2 sidebar-collapsed:h-8">
            <Skeleton className="size-4 shrink-0 rounded-sm bg-sidebar-border" />
            <Skeleton className="h-4 w-28 bg-sidebar-border sidebar-collapsed:hidden" />
          </div>
        ) : (
          <div className="flex h-9 flex-1 items-center gap-2 px-2 sidebar-collapsed:size-8 sidebar-collapsed:flex-none sidebar-collapsed:justify-center sidebar-collapsed:p-0">
            <Skeleton className="size-7 shrink-0 rounded-full bg-sidebar-border" />
            <div className="grid min-w-0 flex-1 gap-1 sidebar-collapsed:hidden">
              <Skeleton className="h-3.5 w-24 bg-sidebar-border" />
              <Skeleton className="h-3 w-16 bg-sidebar-border" />
            </div>
          </div>
        )}
        <Skeleton className="size-8 shrink-0 bg-sidebar-border sidebar-collapsed:hidden" />
      </SidebarHeader>
      <SidebarContent className="overflow-hidden">
        {scope === "organization" ? (
          <>
            <NavigationSkeleton rows={4} label />
            <NavigationSkeleton rows={5} label />
            <NavigationSkeleton rows={4} label />
          </>
        ) : (
          <NavigationSkeleton rows={scope === "settings" ? 4 : 5} />
        )}
      </SidebarContent>
      <SidebarFooter className="border-t p-2">
        <div className="flex h-12 items-center gap-2 px-2 sidebar-collapsed:h-8 sidebar-collapsed:px-0">
          <Skeleton className="size-8 shrink-0 rounded-lg bg-sidebar-border" />
          <Skeleton className="h-4 w-24 bg-sidebar-border sidebar-collapsed:hidden" />
        </div>
      </SidebarFooter>
      <SidebarRail />
    </Sidebar>
  )
}

export function NavigationSkeleton({ rows, label = false }: { rows: number; label?: boolean }) {
  return (
    <SidebarGroup className="shrink-0">
      {label ? (
        <SidebarGroupLabel>
          <Skeleton className="h-3 w-20 bg-sidebar-border" />
        </SidebarGroupLabel>
      ) : null}
      <SidebarMenu>
        {Array.from({ length: rows }, (_, index) => (
          <SidebarMenuItem key={index} className="flex h-8 items-center gap-2 px-2">
            <Skeleton className="size-4 shrink-0 rounded-sm bg-sidebar-border" />
            <Skeleton className="h-3.5 w-24 bg-sidebar-border sidebar-collapsed:hidden" />
          </SidebarMenuItem>
        ))}
      </SidebarMenu>
    </SidebarGroup>
  )
}
