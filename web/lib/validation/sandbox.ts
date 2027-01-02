import { resourceKey } from "@/lib/resource-reference"
import * as z from "zod"
import {
  zGuardrailAssignment,
  zMcpConnectionName,
  zResourceReference,
  zResourceScope,
  zSandboxName,
  zSandboxInference,
  zSkillName,
} from "@/lib/gateway/client/zod.gen"
import { parseHost, tenantHostError } from "./hosts"

const sandboxPackageSchema = z.string({ error: "Package name must be text" }).trim()
const mcpToolConsentSchema = z.boolean({ error: "Tool consent setting must be true or false" })

const selectedMcpToolSchema = z.object({
  name: z.string({ error: "Tool name is required" }).trim().min(1, "Tool name is required"),
  requireConsent: mcpToolConsentSchema,
})

const selectedMcpConnectionSchema = z.object({
  scope: zResourceScope,
  name: z
    .string({ error: "MCP connection name is required" })
    .trim()
    .min(1, "MCP connection name is required")
    .pipe(zMcpConnectionName),
  tools: z
    .array(selectedMcpToolSchema, { error: "MCP tools must be a list" })
    .min(1, "Select at least one MCP tool"),
})

export const sandboxNameSchema = z
  .string({ error: "Sandbox name is required" })
  .trim()
  .min(1, "Sandbox name is required")
  .max(32, "Sandbox name must be at most 32 characters")
  .regex(/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/, "Use lowercase letters, numbers, and hyphens")
  .pipe(zSandboxName)

/*
 * Host canonicalization is part of the domain model: form input accepts user
 * spelling, while the API receives the canonical hostname/CIDR representation.
 */

const parseSandboxHost = (allowPrivate: boolean) => (value: string, ctx: z.RefinementCtx) => {
  const host = parseHost(value, false)
  const message = host
    ? tenantHostError(host, allowPrivate)
    : "Use a hostname, *.hostname, **.hostname, or CIDR range"
  if (!host || message) {
    ctx.addIssue({ code: "custom", message })
    return z.NEVER
  }
  return host
}

const hostSchema = (allowPrivate: boolean) =>
  z
    .string({ error: "Host is required" })
    .trim()
    .min(1, "Host is required")
    .max(253, "Host must be at most 253 characters")
    .transform(parseSandboxHost(allowPrivate))

export const sandboxAllowedHostSchema = hostSchema(false)
export const privateAllowedHostSchema = hostSchema(true)

const hostList = (host: typeof sandboxAllowedHostSchema) =>
  z
    .array(host, { error: "Allowed hosts must be a list" })
    .transform((hosts) => Array.from(new Set(hosts)).sort())

const modelRef = zSandboxInference.shape.default_model.extend({
  provider: z.string().trim().pipe(zSandboxInference.shape.default_model.shape.provider),
  model: z.string().trim().min(1).max(512),
})
export const createSandboxFormSchema = z.object({
  guardrails: zGuardrailAssignment.optional(),
  name: sandboxNameSchema,
  skills: z.array(zResourceReference.extend({ name: zSkillName }), {
    error: "Skills must be a list",
  }),
  packages: z.array(sandboxPackageSchema, { error: "Packages must be a list" }),
  mcpConnectionRefs: z
    .array(selectedMcpConnectionSchema, { error: "MCP connections must be a list" })
    .superRefine((refs, ctx) => {
      const references = new Set<string>()
      for (const [index, ref] of refs.entries()) {
        const reference = resourceKey(ref)
        if (references.has(reference)) {
          ctx.addIssue({
            code: "custom",
            message: "Duplicate MCP connection references are not allowed",
            path: [index, "name"],
          })
          continue
        }
        references.add(reference)

        const toolNames = new Set<string>()
        for (const [toolIndex, tool] of ref.tools.entries()) {
          if (!toolNames.has(tool.name)) {
            toolNames.add(tool.name)
            continue
          }
          ctx.addIssue({
            code: "custom",
            message: "Duplicate enabled tools are not allowed",
            path: [index, "tools", toolIndex, "name"],
          })
        }
      }
    })
    .transform((refs) =>
      refs
        .toSorted((a, b) => a.name.localeCompare(b.name) || a.scope.localeCompare(b.scope))
        .map((ref) => ({
          scope: ref.scope,
          name: ref.name,
          tools: ref.tools.toSorted((a, b) => a.name.localeCompare(b.name)),
        }))
    ),
  allowedHosts: hostList(sandboxAllowedHostSchema),
  inference: zSandboxInference.extend({
    models: z.array(modelRef).min(1).max(500),
    default_model: modelRef,
    small_model: modelRef.optional(),
    attachment_model: modelRef.optional(),
  }),
})

/** A sandbox on a customer cluster can also name private destinations. */
export const createPrivateSandboxFormSchema = createSandboxFormSchema.extend({
  allowedHosts: hostList(privateAllowedHostSchema),
})
