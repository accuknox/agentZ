import { Building2 } from "lucide-react"
import { useState } from "react"
import { createRoot } from "react-dom/client"
import { OrganizationAvatar } from "@/components/ui/avatar"
import {
  Sidebar,
  SidebarContent,
  SidebarGroup,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  useSidebar,
} from "@/components/ui/sidebar"
import { AppSidebarSkeleton } from "@/features/sidebar/sidebar-skeleton"

function Example() {
  const [ready, setReady] = useState(false)
  const { setHideScrollbar } = useSidebar()
  return (
    <>
      {ready ? (
        <Sidebar>
          <SidebarHeader className="min-h-(--workspace-topbar-height) flex-row items-center p-2">
            <SidebarMenu>
              <SidebarMenuItem>
                <SidebarMenuButton className="h-9 sidebar-collapsed:justify-center sidebar-collapsed:p-0!">
                  <OrganizationAvatar className="size-7" logo={null} name="Example" />
                </SidebarMenuButton>
              </SidebarMenuItem>
            </SidebarMenu>
          </SidebarHeader>
          <SidebarContent>
            {[4, 5, 4].map((count, group) => (
              <SidebarGroup key={group}>
                <SidebarGroupLabel>Section</SidebarGroupLabel>
                <SidebarMenu>
                  {Array.from({ length: count }, (_, index) => (
                    <SidebarMenuItem key={index}>
                      <SidebarMenuButton>
                        <Building2 />
                      </SidebarMenuButton>
                    </SidebarMenuItem>
                  ))}
                </SidebarMenu>
              </SidebarGroup>
            ))}
          </SidebarContent>
        </Sidebar>
      ) : (
        <AppSidebarSkeleton scope="organization" />
      )}
      <button onClick={() => setReady(true)}>Load navigation</button>
      <button onClick={() => setHideScrollbar(true)}>Hide scrollbar</button>
      <button onClick={() => setHideScrollbar(false)}>Show scrollbar</button>
    </>
  )
}
createRoot(document.querySelector("main")!).render(
  <SidebarProvider>
    <Example />
  </SidebarProvider>
)
