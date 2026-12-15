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
import { createSandboxFormSchema } from "@/lib/validation/sandbox"
import type { FormState } from "@/data/types"
import * as z from "zod"
import { zSandboxName } from "@/lib/gateway/client/zod.gen"
import { sandboxesTag, skillsTag } from "@/data/cache"
import type { GatewayScope } from "@/lib/gateway/call"

export type SandboxActionScope = GatewayScope & { basePath: string }

export async function deleteSandboxFormAction(
  scope: SandboxActionScope,
  name: string,
  _: FormState,
  _formData: FormData
): Promise<FormState> {
  const sandboxName = zSandboxName.safeParse(name)
  if (!sandboxName.success) {
    return { error: { code: "INVALID_FORM", message: "Invalid sandbox name" } }
  }

  const result = await deleteSandbox({
    ...serverCall(scope.workspaceId, scope.organizationId),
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
  values: z.input<typeof createSandboxFormSchema>
): Promise<FormState> {
  const result = await gatewayAction(
    scope,
    createSandboxFormSchema,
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
      return mode === "update"
        ? updateSandbox({ ...call, path: { sandboxName: values.name }, body })
        : createSandbox({ ...call, body: { name: values.name, ...body } })
    }
  )
  return result.error ? { error: result.error } : { success: true }
}
