"use server"

import "server-only"

import type { Route } from "next"
import { refresh, revalidatePath } from "next/cache"
import { z } from "zod"
import { reserveCluster } from "@/data/clusters"
import { serverCall } from "@/data/gateway"
import { organizationActor } from "@/data/organizations"
import type { FormState } from "@/data/types"
import {
  abandonCluster,
  approveClusterEncryptionKey,
  createClusterEnrollment,
  deleteCluster,
  disconnectCluster,
  replaceClusterEncryptionKey,
  setClusterPlacement,
} from "@/lib/gateway/client"
import { zClusterEncryptionKeyRequest } from "@/lib/gateway/client/zod.gen"
import { clusterFormSchema } from "@/lib/validation/organization"

export type ReserveClusterState = {
  error?: string
  errors?: { name?: string[] }
  href?: Route
}

export async function reserveClusterAction(
  orgSlug: string,
  input: z.input<typeof clusterFormSchema>
): Promise<ReserveClusterState> {
  const parsed = clusterFormSchema.safeParse(input)
  if (!parsed.success) {
    const { id, name } = z.flattenError(parsed.error).fieldErrors
    return id
      ? { error: "This setup is invalid. Reload the page and try again." }
      : { errors: { name } }
  }

  const result = await reserveCluster(orgSlug, parsed.data)
  if ("error" in result) {
    switch (result.error) {
      case "name-taken":
        return {
          errors: {
            name: ["A cluster with this name already exists. Open it from Clusters to continue."],
          },
        }
      case "already-reserved":
        return {
          error: `This setup already reserved “${result.name}”. Open it from Clusters to continue.`,
        }
      case "unavailable":
        return {
          error: "This installation ID is unavailable. Reload the page to start a new setup.",
        }
      case "disabled":
        return { error: "Registering new clusters is turned off for this organization." }
      case "tenant":
        return { error: result.message }
      case "forbidden":
        return { error: "You no longer have permission to register clusters." }
    }
  }

  revalidatePath(`/orgs/${orgSlug}/clusters`)
  return { href: `/orgs/${orgSlug}/clusters/${result.id}` as Route }
}

const forbidden = {
  code: "forbidden",
  message: "You no longer have permission to manage clusters.",
}

async function clusterRequest(orgSlug: string, clusterId: string) {
  const actor = await organizationActor(orgSlug)
  if (!actor || !z.uuid().safeParse(clusterId).success) return
  return { ...serverCall(undefined, actor.organizationId), path: { clusterId } }
}

export type InviteClusterState = { enrollmentId?: string; error?: string; invitation?: string }

export async function inviteClusterAction(
  orgSlug: string,
  clusterId: string
): Promise<InviteClusterState> {
  const request = await clusterRequest(orgSlug, clusterId)
  if (!request) return { error: forbidden.message }
  const { data, error } = await createClusterEnrollment(request)
  refresh()
  return error
    ? { error: error.message }
    : { enrollmentId: data.cluster.enrollment?.id, invitation: data.invitation }
}

export async function disconnectClusterAction(
  orgSlug: string,
  clusterId: string
): Promise<FormState> {
  const request = await clusterRequest(orgSlug, clusterId)
  if (!request) return { error: forbidden }
  const { error } = await disconnectCluster(request)
  if (error) return { error }
  refresh()
  return { success: true }
}

export async function deleteClusterAction(orgSlug: string, clusterId: string): Promise<FormState> {
  const request = await clusterRequest(orgSlug, clusterId)
  if (!request) return { error: forbidden }
  const { error } = await deleteCluster(request)
  if (error) return { error }
  // Revalidating would render the deleted cluster's page again before the caller leaves it.
  return { success: true }
}

export async function abandonClusterAction(orgSlug: string, clusterId: string): Promise<FormState> {
  const request = await clusterRequest(orgSlug, clusterId)
  if (!request) return { error: forbidden }
  const { error } = await abandonCluster(request)
  if (error) return { error }
  revalidatePath(`/orgs/${orgSlug}/clusters`)
  refresh()
  return { success: true }
}

export async function setClusterPlacementAction(
  orgSlug: string,
  clusterId: string,
  enabled: boolean
): Promise<{ error?: string }> {
  const request = await clusterRequest(orgSlug, clusterId)
  if (!request || typeof enabled !== "boolean") return { error: forbidden.message }
  const { error } = await setClusterPlacement({ ...request, body: { enabled } })
  if (error) return { error: error.message }
  refresh()
  return {}
}

type EncryptionKeyRequest = typeof approveClusterEncryptionKey | typeof replaceClusterEncryptionKey

async function changeEncryptionKey(
  send: EncryptionKeyRequest,
  orgSlug: string,
  clusterId: string,
  fingerprint: string
): Promise<{ error?: string }> {
  const request = await clusterRequest(orgSlug, clusterId)
  const body = zClusterEncryptionKeyRequest.safeParse({ fingerprint })
  if (!request || !body.success) return { error: forbidden.message }
  const { error } = await send({ ...request, body: body.data })
  refresh()
  return error ? { error: error.message } : {}
}

/** Approves exactly the fingerprint the person compared. The gateway rejects any other key. */
export async function approveClusterEncryptionKeyAction(
  orgSlug: string,
  clusterId: string,
  fingerprint: string
) {
  return changeEncryptionKey(approveClusterEncryptionKey, orgSlug, clusterId, fingerprint)
}

export async function replaceClusterEncryptionKeyAction(
  orgSlug: string,
  clusterId: string,
  fingerprint: string
) {
  return changeEncryptionKey(replaceClusterEncryptionKey, orgSlug, clusterId, fingerprint)
}
