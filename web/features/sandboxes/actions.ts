"use server"

import "server-only"
import { gatewayAction, serverCall } from "@/data/gateway"

import { invalidateRoute } from "@/data/route-memory"
import { updateTag } from "next/cache"
import {
  createSandbox,
  deleteSandbox,
  updateSandbox,
  type McpConnectionRef,
} from "@/lib/gateway/client"
import { createPrivateSandboxFormSchema, createSandboxFormSchema } from "@/lib/validation/sandbox"
import type { FormState } from "@/data/types"
import * as z from "zod"
import { zSandboxName } from "@/lib/gateway/client/zod.gen"
import { sandboxesTag, skillsTag } from "@/data/cache"
import type { GatewayScope } from "@/lib/gateway/call"

export type SandboxActionScope = GatewayScope & {
  basePath: string
  /** The sandbox runs on a customer cluster. The gateway makes the final check. */
  privateHosts?: boolean
  revision?: string
}

export async function deleteSandboxFormAction(
  scope: SandboxActionScope,
  name: string,
  _: FormState,
  formData: FormData
): Promise<FormState> {
  const sandboxName = zSandboxName.safeParse(name)
  if (!sandboxName.success) {
    return { error: { code: "INVALID_FORM", message: "Invalid sandbox name" } }
  }

  const call = serverCall(scope.workspaceId, scope.organizationId, scope.installationId)
  const result = await deleteSandbox({
    ...call,
    headers: {
      ...call.headers,
      "Idempotency-Key": String(formData.get("operation") ?? crypto.randomUUID()),
      "If-Match": String(formData.get("revision") ?? ""),
    },
    path: { sandboxName: sandboxName.data },
  })
  if (result.error) {
    return { error: result.error }
  }

  await invalidateRoute(`${scope.basePath}/update/${encodeURIComponent(sandboxName.data)}`)
  updateTag(sandboxesTag)
  updateTag(skillsTag)
  return { success: true }
}

export async function saveSandboxAction(
  scope: SandboxActionScope,
  mode: "create" | "update",
  values: z.input<typeof createSandboxFormSchema>,
  operation = crypto.randomUUID()
): Promise<FormState> {
  const result = await gatewayAction(
    scope,
    scope.privateHosts ? createPrivateSandboxFormSchema : createSandboxFormSchema,
    values,
    "Sandbox configuration is invalid",
    [sandboxesTag, skillsTag],
    (call, values) => {
      const body = {
        guardrails: values.guardrails,
        allowed_hosts: values.allowedHosts,
        inference: values.inference,
        mcp_connection_refs: values.mcpConnectionRefs.map((ref): McpConnectionRef => ({
          name: ref.name,
          scope: ref.scope,
          tools: ref.tools.map((tool) => ({
            name: tool.name,
            require_consent: tool.requireConsent,
          })),
        })),
        packages: values.packages,
        skills: values.skills,
      }
      const headers = { ...call.headers, "Idempotency-Key": operation }
      return mode === "update"
        ? updateSandbox({
            ...call,
            headers: { ...headers, "If-Match": scope.revision ?? "" },
            path: { sandboxName: values.name },
            body,
          })
        : createSandbox({ ...call, headers, body: { name: values.name, ...body } })
    }
  )
  return result.error ? { error: result.error } : { success: true }
}
