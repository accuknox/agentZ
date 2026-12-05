import { readFileSync } from "node:fs"

import { client } from "./client/client.gen"
import { zError } from "./client/zod.gen"

const gatewayUrl = process.env.AGENTZ_GATEWAY_URL?.trim()
const gatewayBaseUrl = gatewayUrl ? gatewayUrl.replace(/\/+$/, "") : "http://localhost:8090"
const gatewayTokenPath = process.env.AGENTZ_GATEWAY_TOKEN_PATH?.trim()

client.setConfig({
  auth: () => {
    if (!gatewayTokenPath) {
      return undefined
    }

    const token = readFileSync(gatewayTokenPath, "utf8").trim()
    return token || undefined
  },
  baseUrl: gatewayBaseUrl,
})

/** The Agent the gateway tools act as. */
export function agentName() {
  const name = process.env.AGENTZ_AGENT_NAME?.trim()
  if (!name) {
    throw new Error("AGENTZ_AGENT_NAME is not set. Configure the agent runtime first.")
  }
  return name
}

/** The Error a tool throws when the gateway rejects its call. */
export function gatewayError(action: string, response: unknown) {
  const error = zError.safeParse(response)
  if (!error.success) {
    return new Error(`${action} failed because the gateway returned an invalid error response.`)
  }
  const { code, message, errors = [], details, locked_workflows = [] } = error.data
  const lines = [`${action} failed.`, `${code}: ${message}`]
  for (const { workflow_name, agent_name, lock } of locked_workflows) {
    const by = lock.actor ? ` by ${lock.actor.name ?? lock.actor.email ?? lock.actor.id}` : ""
    const since = lock.changed_at ? ` since ${lock.changed_at}` : ""
    lines.push(`Workflow ${workflow_name} on agent ${agent_name} is locked${by}${since}.`)
  }
  for (const field of errors) {
    lines.push(`${field.field}: ${field.message}`)
  }
  if (details !== undefined) {
    lines.push(`details: ${JSON.stringify(details)}`)
  }
  return new Error(lines.join("\n"))
}

export * from "./client"
export * from "./client/zod.gen"
