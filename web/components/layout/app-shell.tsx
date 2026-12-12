import { Suspense, type ReactNode } from "react"
import { AdministrationLoadingState } from "@/components/administration"
import { SidebarInset } from "@/components/ui/sidebar"

export function AppShell({ children, sidebar }: { children: ReactNode; sidebar: ReactNode }) {
  return (
    <>
      {sidebar}
      <SidebarInset className="h-svh max-h-svh" id="main-content">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-x-hidden overflow-y-auto">
          <Suspense fallback={<AdministrationLoadingState />}>{children}</Suspense>
        </div>
      </SidebarInset>
    </>
  )
}
