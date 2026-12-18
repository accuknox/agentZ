import { Suspense } from "react"
import { redirect } from "next/navigation"
import { AdministrationLayout } from "@/components/administration"
import { AppShell } from "@/components/layout/app-shell"
import { AppSidebar } from "@/features/sidebar/sidebar"
import { AppSidebarSkeleton } from "@/features/sidebar/sidebar-skeleton"
import { ThemeSync } from "@/components/theme-sync"
import { getOrganizationSession } from "@/data/organizations"
import { getCurrentUserPreferences } from "@/data/user-preferences"

export default function AccountLayout({ children }: { children: React.ReactNode }) {
  return (
    <AppShell
      sidebar={
        <Suspense fallback={<AppSidebarSkeleton scope="settings" />}>
          <AccountSidebar />
        </Suspense>
      }
    >
      <Suspense fallback={null}>
        <AccountAuthGate />
      </Suspense>
      <AdministrationLayout>{children}</AdministrationLayout>
    </AppShell>
  )
}

async function AccountAuthGate() {
  const [organizationSession, preferences] = await Promise.all([
    getOrganizationSession(),
    getCurrentUserPreferences({ required: false }),
  ])
  if (!organizationSession) redirect("/signin")
  return <ThemeSync theme={preferences.theme} />
}

async function AccountSidebar() {
  const organizationSession = await getOrganizationSession()
  if (!organizationSession) return null
  return (
    <AppSidebar
      activeOrganizationId={organizationSession.activeOrganizationId}
      organizations={organizationSession.organizations}
      scope={{
        hasAppDestination: organizationSession.organizations.length > 0,
        kind: "settings",
      }}
      user={{
        email: organizationSession.session.user.email,
        image: organizationSession.session.user.image,
        name: organizationSession.session.user.name,
      }}
    />
  )
}
