"use server"

import "server-only"
import { gatewayAction, serverCall } from "@/data/gateway"

import { randomUUID } from "node:crypto"
import { getDB, schema } from "@/db"
import { getAuthSession } from "@/lib/auth"
import {
  createGuardrailConnection,
  updateGuardrailConnection,
  deleteGuardrailConnection,
  createGuardrailPolicy,
  updateGuardrailPolicy,
  deleteGuardrailPolicy,
  updateGuardrailSettings,
  getEffectiveGuardrails,
  type CreateGuardrailConnectionData,
  type GuardrailAssignment,
  type GuardrailPolicyInput,
  type GuardrailSettings,
} from "@/lib/gateway/client"
import {
  zGuardrailAssignment,
  zGuardrailConnectionInputWritable,
  zGuardrailPolicyInput,
  zGuardrailSettings,
} from "@/lib/gateway/client/zod.gen"
import { getExternalAgentGuardrails } from "@/data/external-agents"
import { getApplicationGuardrails } from "@/data/delegations"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import { sandboxesTag } from "@/data/cache"

export type GuardrailActionScope = { workspaceId?: string }

export async function saveGuardrailConnectionAction(
  scope: GuardrailActionScope,
  body: CreateGuardrailConnectionData["body"],
  existing = false
) {
  return gatewayAction(
    scope,
    zGuardrailConnectionInputWritable,
    body,
    "Check provider fields",
    [],
    (call, body) =>
      existing
        ? updateGuardrailConnection({ ...call, path: { name: body.name }, body })
        : createGuardrailConnection({ ...call, body })
  )
}

export async function deleteGuardrailConnectionAction(scope: GuardrailActionScope, name: string) {
  const result = await deleteGuardrailConnection({
    path: { name },
    ...serverCall(scope.workspaceId),
  })
  if (result.error) return { error: result.error }
  return { success: true }
}

export async function saveGuardrailPolicyAction(
  scope: GuardrailActionScope,
  body: GuardrailPolicyInput,
  existing = false
) {
  return gatewayAction(
    scope,
    zGuardrailPolicyInput,
    body,
    "Check policy fields",
    [sandboxesTag],
    (call, body) =>
      existing
        ? updateGuardrailPolicy({ ...call, path: { name: body.name }, body })
        : createGuardrailPolicy({ ...call, body })
  )
}

export async function deleteGuardrailPolicyAction(scope: GuardrailActionScope, name: string) {
  const result = await deleteGuardrailPolicy({
    path: { name },
    ...serverCall(scope.workspaceId),
  })
  if (result.error) return { error: result.error }
  return { success: true }
}

export async function saveGuardrailSettingsAction(settings: GuardrailSettings) {
  return gatewayAction(
    {},
    zGuardrailSettings,
    settings,
    "Check organization settings",
    [sandboxesTag],
    (call, body) => updateGuardrailSettings({ ...call, body })
  )
}

export async function saveExternalAgentGuardrailsAction(
  orgSlug: string,
  workspaceSlug: string,
  clientId: string,
  input: GuardrailAssignment
) {
  const parsed = zGuardrailAssignment.safeParse(input)
  if (!parsed.success) return { error: "Check policy assignments." }
  const [access, session] = await Promise.all([
    getExternalAgentGuardrails(orgSlug, workspaceSlug, clientId),
    getAuthSession(),
  ])
  if (!access || !session)
    return { error: "This external agent does not have editable guardrails in this workspace." }
  const validated = await getEffectiveGuardrails({
    client: getGatewayServerClient(access.workspaceId),
    headers: { "X-AgentZ-Workspace-ID": access.workspaceId },
    body: { assignment: parsed.data, client_id: clientId },
  })
  if (validated.error) return { error: validated.error.message }
  const policies = parsed.data.policies ?? []
  await getDB().transaction(async (tx) => {
    await tx
      .insert(schema.guardrailClientAccess)
      .values({
        organizationId: access.organizationId,
        workspaceId: access.workspaceId,
        clientId,
        policies,
      })
      .onConflictDoUpdate({
        target: [
          schema.guardrailClientAccess.organizationId,
          schema.guardrailClientAccess.workspaceId,
          schema.guardrailClientAccess.clientId,
        ],
        set: { policies, updatedAt: new Date() },
      })
    await tx.insert(schema.eventTrailEvents).values({
      id: `event-trail-${randomUUID()}`,
      organizationId: access.organizationId,
      workspaceId: access.workspaceId,
      actorId: session.session.user.id,
      actorType: "user",
      action: "guardrails.external_agent.update",
      category: "guardrails",
      result: "succeeded",
      targetId: clientId,
      targetType: "external_access_guardrails",
    })
  })
  return { success: true }
}

export async function saveApplicationGuardrailsAction(
  organizationId: string,
  clientId: string,
  input: GuardrailAssignment
) {
  const parsed = zGuardrailAssignment.safeParse(input)
  if (!parsed.success) return { error: "Check policy assignments." }
  const policies = parsed.data.policies ?? []
  if (policies.some((ref) => ref.scope !== "Organisation"))
    return { error: "Applications can only use organization policies." }
  const access = await getApplicationGuardrails(organizationId, clientId)
  if (!access) return { error: "This application does not have editable guardrails." }
  const validated = await getEffectiveGuardrails({
    client: getGatewayServerClient(),
    body: { assignment: parsed.data },
  })
  if (validated.error) return { error: validated.error.message }
  await getDB().transaction(async (tx) => {
    await tx
      .insert(schema.applicationGuardrails)
      .values({ clientId, policies })
      .onConflictDoUpdate({
        target: schema.applicationGuardrails.clientId,
        set: { policies, updatedAt: new Date() },
      })
    await tx.insert(schema.eventTrailEvents).values({
      id: `event-trail-${randomUUID()}`,
      organizationId,
      actorId: access.userId,
      actorType: "user",
      action: "guardrails.application.update",
      category: "guardrails",
      result: "succeeded",
      targetId: clientId,
      targetType: "external_access_guardrails",
    })
  })
  return { success: true }
}
