"use server"

import "server-only"
import { findSandbox } from "@/data/sandbox.queries"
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

type SandboxFormValues = Omit<z.input<typeof createSandboxFormSchema>, "name">
export type SandboxActionScope = {
  basePath: string
  workspaceId?: string
}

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

  const { sandbox, error } = await findSandbox(sandboxName.data, scope.workspaceId)
  if (error) return { error }
  if (sandbox?.metadata.referenced_by_agent)
    return {
      error: {
        code: "ENVIRONMENT_REFERENCED",
        message: "Sandbox is referenced by one or more agents",
      },
    }
  const result = await deleteSandbox({
    ...serverCall(scope.workspaceId),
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
      const body = sandboxRequestBody(values)
      return mode === "update"
        ? updateSandbox({ ...call, path: { sandboxName: values.name }, body })
        : createSandbox({ ...call, body: { name: values.name, ...body } })
    }
  )
  return result.error ? { error: result.error } : { success: true }
}

function sandboxRequestBody(values: SandboxFormValues) {
  return {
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
}
