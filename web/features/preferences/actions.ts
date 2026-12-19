"use server"

import "server-only"

import * as z from "zod"
import { zChatInputRequest } from "@/lib/gateway/client/zod.gen"
import { userPreferencesTag } from "@/data/cache"
import { refresh, updateTag } from "next/cache"
import {
  saveCurrentUserPreferences,
  themePreferences,
  type UserPreferences,
} from "@/data/user-preferences"

const preferenceChange = z.union([
  z.strictObject({ hideAllScrollbars: z.boolean() }),
  z.strictObject({ followUpBehavior: zChatInputRequest.shape.delivery }),
  z.strictObject({ showReasoningAndTools: z.boolean() }),
  z.strictObject({ showTourButton: z.boolean() }),
  z.strictObject({ theme: z.enum(themePreferences) }),
  z.strictObject({ updateSandbox: z.boolean() }),
])

export async function savePreferenceAction(
  change: Partial<UserPreferences>
): Promise<UserPreferences | null> {
  const parsed = preferenceChange.safeParse(change)
  if (!parsed.success) return null

  try {
    const preferences = await saveCurrentUserPreferences(parsed.data)
    updateTag(userPreferencesTag)
    refresh()
    return preferences
  } catch {
    return null
  }
}
