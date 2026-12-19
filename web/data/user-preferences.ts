import "server-only"

import { cacheLife, cacheTag } from "next/cache"
import { userPreferencesTag } from "./cache"
import { cache } from "react"
import { eq } from "drizzle-orm"
import { getDB, schema } from "@/db"
import { getAuthSession } from "@/lib/auth"
import { dayjs } from "@/lib/format"

export const themePreferences = ["system", "light", "dark"] as const

export type ThemePreference = (typeof themePreferences)[number]

const preferenceColumns = {
  theme: schema.userPreferences.theme,
  followUpBehavior: schema.userPreferences.followUpBehavior,
  updateSandbox: schema.userPreferences.updateSandbox,
  showTourButton: schema.userPreferences.showTourButton,
  hideAllScrollbars: schema.userPreferences.hideAllScrollbars,
  showReasoningAndTools: schema.userPreferences.showReasoningAndTools,
}

export type UserPreferences = Pick<
  typeof schema.userPreferences.$inferSelect,
  keyof typeof preferenceColumns
>

const defaultUserPreferences: UserPreferences = {
  theme: "system",
  followUpBehavior: "steer",
  updateSandbox: false,
  showTourButton: true,
  hideAllScrollbars: false,
  showReasoningAndTools: true,
}

// Root and page layouts share the read even when sign-in requirements differ.
const readCurrentUserPreferences = cache(async (): Promise<UserPreferences | null> => {
  const authSession = await getAuthSession()
  return authSession ? readUserPreferences(authSession.session.user.id) : null
})

async function readUserPreferences(userId: string): Promise<UserPreferences> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(userPreferencesTag)
  const [row] = await getDB()
    .select(preferenceColumns)
    .from(schema.userPreferences)
    .where(eq(schema.userPreferences.userId, userId))
    .limit(1)

  return row ?? defaultUserPreferences
}

export async function getCurrentUserPreferences({
  required = true,
}: { required?: boolean } = {}): Promise<UserPreferences> {
  const preferences = await readCurrentUserPreferences()
  if (preferences) return preferences
  if (required) throw new Error("unauthorized")
  return defaultUserPreferences
}

export async function saveCurrentUserPreferences(
  change: Partial<UserPreferences>
): Promise<UserPreferences> {
  const authSession = await getAuthSession()
  if (!authSession) {
    throw new Error("unauthorized")
  }
  const { session } = authSession

  const [preferences] = await getDB()
    .insert(schema.userPreferences)
    .values({
      ...change,
      userId: session.user.id,
    })
    .onConflictDoUpdate({
      target: schema.userPreferences.userId,
      set: {
        ...change,
        updatedAt: dayjs().toDate(),
      },
    })
    .returning(preferenceColumns)

  if (!preferences) throw new Error("Preference was not saved")
  return preferences
}
