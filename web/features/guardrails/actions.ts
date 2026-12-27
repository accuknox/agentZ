"use server"

import "server-only"
import { gatewayAction, serverCall } from "@/data/gateway"

import { randomUUID } from "node:crypto"
import * as z from "zod"
import { getDB, schema } from "@/db"
import { getAuthSession } from "@/lib/auth"
import type { GatewayScope } from "@/lib/gateway/call"
import {
  createGuardrailConnection,
  updateGuardrailConnection,
  deleteGuardrailConnection,
  createGuardrailPolicy,
  updateGuardrailPolicy,
  deleteGuardrailPolicy,
  updateGuardrailSettings,
  getEffectiveGuardrails,
  prepareGuardrailConnectionCredential,
  prepareGuardrailConnectionReplacement,
  submitGuardrailConnectionCredential,
  submitGuardrailConnectionReplacement,
  cancelGuardrailConnectionCredential,
  cancelGuardrailConnectionReplacement,
  type CreateGuardrailConnectionData,
  type Credential,
  type Error as GatewayError,
  type GuardrailAssignment,
  type GuardrailPolicyInput,
  type GuardrailSettings,
  type PreparedCredential,
} from "@/lib/gateway/client"
import {
  zGuardrailAssignment,
  zGuardrailConnectionInputWritable,
  zGuardrailPolicyInput,
  zGuardrailSettings,
  zPrepareGuardrailConnectionCredentialRequest,
  zSubmitCredentialRequest,
} from "@/lib/gateway/client/zod.gen"
import { getExternalAgentGuardrails } from "@/data/external-agents"
import { getApplicationGuardrails } from "@/data/delegations"
import { sandboxesTag } from "@/data/cache"

export type GuardrailActionScope = GatewayScope & {
  /** The customer cluster that holds these resources. Unset for Hosted. */
  cluster?: { id: string; name: string }
}

/** One attempt to save. Repeating it after a lost response cannot save twice. */
export type GuardrailAttempt = { operation: string; revision?: string }

const attemptSchema = z.object({ operation: z.uuid(), revision: z.string().optional() })

function attemptHeaders<Headers extends object | undefined>(
  headers: Headers,
  attempt: GuardrailAttempt
) {
  const { operation, revision } = attemptSchema.parse(attempt)
  return { ...headers, "Idempotency-Key": operation, "If-Match": revision ?? "" }
}

export async function saveGuardrailConnectionAction(
  scope: GuardrailActionScope,
  body: CreateGuardrailConnectionData["body"],
  attempt: GuardrailAttempt
) {
  return gatewayAction(
    scope,
    zGuardrailConnectionInputWritable,
    body,
    "Check provider fields",
    [],
    (call, body) => {
      const headers = attemptHeaders(call.headers, attempt)
      return attempt.revision
        ? updateGuardrailConnection({ ...call, headers, path: { name: body.name }, body })
        : createGuardrailConnection({ ...call, headers, body })
    }
  )
}

export type GuardrailCredentialSettings = {
  connection: Omit<z.input<typeof zPrepareGuardrailConnectionCredentialRequest>, "id">
  /** Set for a provider that already exists. */
  revision?: string
}

/** Authorizes credentials for the browser to encrypt. It never receives their values. */
export async function prepareGuardrailCredentialAction(
  scope: GuardrailActionScope,
  id: string,
  { connection, revision }: GuardrailCredentialSettings
): Promise<{ prepared: PreparedCredential } | { error: GatewayError }> {
  const { data, error } = await gatewayAction(
    scope,
    zPrepareGuardrailConnectionCredentialRequest,
    { ...connection, id },
    "Check provider fields",
    [],
    (call, body) =>
      revision
        ? prepareGuardrailConnectionReplacement({
            ...call,
            headers: { ...call.headers, "If-Match": revision },
            path: { name: body.name },
            body,
          })
        : prepareGuardrailConnectionCredential({ ...call, body })
  )
  return error ? { error } : { prepared: data }
}

/** Relays encrypted credentials. name is unset while they create the provider. */
export async function submitGuardrailCredentialAction(
  scope: GuardrailActionScope,
  name: string | undefined,
  id: string,
  envelope: string
): Promise<{ credential: Credential } | { error: GatewayError }> {
  const { data, error } = await gatewayAction(
    scope,
    zSubmitCredentialRequest.extend({ id: z.uuid() }),
    { id, envelope },
    "The encrypted credentials are invalid",
    [],
    (call, { id, envelope }) =>
      name === undefined
        ? submitGuardrailConnectionCredential({
            ...call,
            path: { credentialId: id },
            body: { envelope },
          })
        : submitGuardrailConnectionReplacement({
            ...call,
            path: { name, credentialId: id },
            body: { envelope },
          })
  )
  return error ? { error } : { credential: data }
}

export async function cancelGuardrailCredentialAction(
  scope: GuardrailActionScope,
  name: string | undefined,
  id: string
) {
  return gatewayAction(
    scope,
    z.object({ id: z.uuid() }),
    { id },
    "This request is invalid",
    [],
    (call, { id }) =>
      name === undefined
        ? cancelGuardrailConnectionCredential({ ...call, path: { credentialId: id } })
        : cancelGuardrailConnectionReplacement({ ...call, path: { name, credentialId: id } })
  )
}

export async function deleteGuardrailConnectionAction(
  scope: GuardrailActionScope,
  name: string,
  attempt: GuardrailAttempt
) {
  const call = serverCall(scope.workspaceId, scope.organizationId, scope.installationId)
  const result = await deleteGuardrailConnection({
    ...call,
    headers: attemptHeaders(call.headers, attempt),
    path: { name },
  })
  if (result.error) return { error: result.error }
  return { success: true }
}

export async function saveGuardrailPolicyAction(
  scope: GuardrailActionScope,
  body: GuardrailPolicyInput,
  attempt: GuardrailAttempt
) {
  return gatewayAction(
    scope,
    zGuardrailPolicyInput,
    body,
    "Check policy fields",
    [sandboxesTag],
    (call, body) => {
      const headers = attemptHeaders(call.headers, attempt)
      return attempt.revision
        ? updateGuardrailPolicy({ ...call, headers, path: { name: body.name }, body })
        : createGuardrailPolicy({ ...call, headers, body })
    }
  )
}

export async function deleteGuardrailPolicyAction(
  scope: GuardrailActionScope,
  name: string,
  attempt: GuardrailAttempt
) {
  const call = serverCall(scope.workspaceId, scope.organizationId, scope.installationId)
  const result = await deleteGuardrailPolicy({
    ...call,
    headers: attemptHeaders(call.headers, attempt),
    path: { name },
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
    ...serverCall(access.workspaceId),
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
  input: GuardrailAssignment,
  installationId?: string
) {
  const parsed = zGuardrailAssignment.safeParse(input)
  if (!parsed.success) return { error: "Check policy assignments." }
  const policies = parsed.data.policies ?? []
  if (policies.some((ref) => ref.scope !== "Organisation"))
    return { error: "Applications can only use organization policies." }
  const access = await getApplicationGuardrails(organizationId, clientId, installationId)
  if (!access) return { error: "This application does not have editable guardrails." }
  const validated = await getEffectiveGuardrails({
    ...serverCall(undefined, organizationId, installationId),
    body: { assignment: parsed.data },
  })
  if (validated.error) return { error: validated.error.message }
  await getDB().transaction(async (tx) => {
    await tx
      .insert(schema.applicationGuardrails)
      .values({ clientId, installationId, policies })
      .onConflictDoUpdate({
        target: [
          schema.applicationGuardrails.clientId,
          schema.applicationGuardrails.installationId,
        ],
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
