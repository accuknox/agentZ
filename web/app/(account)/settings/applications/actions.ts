"use server"

import { revalidatePath } from "next/cache"
import { disconnectOAuthApplication, revokeAPIKey, rotateAPIKey } from "@/data/delegations"

export async function disconnectApplicationAction(clientId: string) {
  try {
    await disconnectOAuthApplication(clientId)
    revalidatePath("/settings/applications")
    return { disconnected: true }
  } catch (error) {
    return {
      error: error instanceof Error ? error.message : "The application could not be disconnected.",
    }
  }
}

export async function revokeAPIKeyAction(id: string) {
  try {
    await revokeAPIKey(id)
    revalidatePath("/settings/applications")
    revalidatePath("/orgs", "layout")
    return { revoked: true }
  } catch (error) {
    return { error: error instanceof Error ? error.message : "The API key could not be revoked." }
  }
}

export async function rotateAPIKeyAction(id: string, start: string) {
  try {
    return await rotateAPIKey(id, start)
  } catch (error) {
    return { error: error instanceof Error ? error.message : "The API key could not be rotated." }
  } finally {
    revalidatePath("/settings/applications")
  }
}
