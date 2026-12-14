import { getAuthSession } from "@/lib/auth"
import type { Metadata } from "next"
import { Suspense } from "react"
import { AdministrationPageHeader } from "@/components/administration"
import { getCurrentUserPreferences } from "@/data/user-preferences"
import { PreferencesForm, PreferencesSkeleton } from "@/features/preferences/preferences-form"

export const metadata: Metadata = {
  title: "Preferences",
}

export default function PreferencesPage() {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader title="Preferences" />
      <Suspense fallback={<PreferencesSkeleton />}>
        <Preferences />
      </Suspense>
    </div>
  )
}

async function Preferences() {
  if (!(await getAuthSession())) return null
  return <PreferencesForm initialState={{ preferences: await getCurrentUserPreferences() }} />
}
