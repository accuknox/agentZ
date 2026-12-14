import { readFileSync } from "node:fs"

import { client } from "./client/client.gen"
import { zError } from "./client/zod.gen"

const gatewayUrl = process.env.AGENTZ_GATEWAY_URL?.trim()
const gatewayBaseUrl = gatewayUrl ? gatewayUrl.replace(/\/+$/, "") : "http://localhost:8090"
const gatewayTokenPath = process.env.AGENTZ_GATEWAY_TOKEN_PATH?.trim()

const preConnectErrorCodes = new Set([
  "ECONNREFUSED",
  "ConnectionRefused",
  "FailedToOpenSocket",
  "ENOTFOUND",
  "EAI_AGAIN",
  "EHOSTUNREACH",
  "ENETUNREACH",
  "ECONNABORTED",
])

const idempotentMethods = new Set(["GET", "HEAD", "OPTIONS", "PUT", "DELETE", "PATCH"])
const retryableStatuses = new Set([502, 503, 504])

const defaultRetryBudgetMs = 25_000
const defaultInitialDelayMs = 250
const defaultMaxDelayMs = 2_000

export type RetryOptions = {
  budgetMs?: number
  initialDelayMs?: number
  maxDelayMs?: number
  now?: () => number
  sleep?: (ms: number, signal?: AbortSignal | null) => Promise<void>
}

function errorCode(error: unknown): string | undefined {
  if (typeof error !== "object" || error === null) {
    return undefined
  }
  const direct = (error as { code?: unknown }).code
  if (typeof direct === "string" && direct) {
    return direct
  }
  return errorCode((error as { cause?: unknown }).cause)
}

function isAbortError(error: unknown): boolean {
  return error instanceof Error && error.name === "AbortError"
}

function shouldRetryError(method: string, error: unknown): boolean {
  if (isAbortError(error)) {
    return false
  }
  const code = errorCode(error)
  if (code && preConnectErrorCodes.has(code)) {
    return true
  }
  return idempotentMethods.has(method)
}

function sleepWithSignal(ms: number, signal?: AbortSignal | null): Promise<void> {
  if (signal?.aborted) {
    return Promise.reject(signal.reason)
  }
  return new Promise((resolve, reject) => {
    const onAbort = () => {
      clearTimeout(timer)
      reject(signal?.reason)
    }
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort)
      resolve()
    }, ms)
    signal?.addEventListener("abort", onAbort, { once: true })
  })
}

/**
 * Wraps fetch to ride out short gateway restarts. Pre-connect failures retry for
 * every method because the gateway never received the request; transient
 * gateway responses and post-connect drops retry only for idempotent methods.
 */
export function createGatewayFetch(
  baseFetch: typeof fetch = fetch,
  options: RetryOptions = {}
): typeof fetch {
  const budgetMs = options.budgetMs ?? defaultRetryBudgetMs
  const initialDelayMs = options.initialDelayMs ?? defaultInitialDelayMs
  const maxDelayMs = options.maxDelayMs ?? defaultMaxDelayMs
  const now = options.now ?? Date.now
  const sleep = options.sleep ?? sleepWithSignal

  return (async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase()
    const signal = init?.signal ?? (input instanceof Request ? input.signal : undefined)
    const deadline = now() + budgetMs
    let delayMs = initialDelayMs

    for (;;) {
      const attempt = input instanceof Request ? input.clone() : input
      let response: Response | undefined
      let caught: unknown
      let failed = false

      try {
        response = await baseFetch(attempt, init)
      } catch (error) {
        failed = true
        caught = error
      }

      if (!failed && response) {
        if (!retryableStatuses.has(response.status) || !idempotentMethods.has(method)) {
          return response
        }
        const remaining = deadline - now()
        if (signal?.aborted || remaining <= 0) {
          return response
        }
        await response.body?.cancel().catch(() => {})
        await sleep(Math.min(delayMs, remaining), signal)
        delayMs = Math.min(delayMs * 2, maxDelayMs)
        continue
      }

      const remaining = deadline - now()
      if (signal?.aborted || remaining <= 0 || !shouldRetryError(method, caught)) {
        throw caught
      }
      await sleep(Math.min(delayMs, remaining), signal)
      delayMs = Math.min(delayMs * 2, maxDelayMs)
    }
  }) as typeof fetch
}

client.setConfig({
  auth: () => {
    if (!gatewayTokenPath) {
      return undefined
    }

    const token = readFileSync(gatewayTokenPath, "utf8").trim()
    return token || undefined
  },
  baseUrl: gatewayBaseUrl,
  fetch: createGatewayFetch(),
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
  if (details != null) {
    lines.push(`details: ${JSON.stringify(details)}`)
  }
  return new Error(lines.join("\n"))
}

export * from "./client"
export * from "./client/zod.gen"
