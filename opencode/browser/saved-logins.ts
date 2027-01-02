import { readFile } from "node:fs/promises"
import type { IncomingMessage } from "node:http"
import { request } from "node:https"
import { json } from "node:stream/consumers"
import { setTimeout as sleep } from "node:timers/promises"
import { z } from "zod"

const zAssigned = z.array(z.object({ name: z.string() }))
const zCredential = z.object({ username: z.string(), password: z.string().min(1) })

/** Saved logins could not be read. Nothing was entered, so trying again is safe. */
export class LoginsUnavailable extends Error {
  constructor() {
    super(
      "Saved sign-ins are temporarily unavailable. Nothing was entered on this step. Try again shortly, and tell the person if it keeps failing."
    )
  }
}

async function requestLogins(method: "GET" | "POST", path: string, host: string) {
  const { LOGINS_CA_PATH, LOGINS_TOKEN_PATH, LOGINS_URL } = process.env
  if (!LOGINS_CA_PATH || !LOGINS_TOKEN_PATH) throw new Error("not configured")
  const url = new URL(path, LOGINS_URL)
  if (url.protocol !== "https:") throw new Error("not HTTPS")
  url.searchParams.set("host", host)
  // Only the workspace CA is trusted, and the certificate must name the service.
  const ca = await readFile(LOGINS_CA_PATH)
  const headers = { authorization: `Bearer ${await readFile(LOGINS_TOKEN_PATH, "utf8")}` }
  const signal = AbortSignal.timeout(5000)
  const response = await new Promise<IncomingMessage>((resolve, reject) => {
    request(url, { method, ca, headers, signal }, resolve).on("error", reject).end()
  })
  if (response.statusCode === 200) return json(response)
  response.destroy()
  // The login was revoked or replaced after it was listed.
  if (response.statusCode === 404) return
  throw new Error(`HTTP ${response.statusCode}`)
}

async function readLogins<T>(
  schema: z.ZodType<T>,
  ...[method, path, host]: Parameters<typeof requestLogins>
) {
  for (let attempt = 1; ; attempt++) {
    try {
      const body = await requestLogins(method, path, host)
      if (body === undefined) return
      return schema.parse(body)
    } catch {
      // Parser errors can quote credentials. Keep them out of logs and tool output.
      if (attempt === 3) {
        console.error(`Website logins are unavailable: ${method} failed after three attempts`)
        throw new LoginsUnavailable()
      }
      await sleep(attempt * 250)
    }
  }
}

/** Resolves the only login assigned to a host. Throws LoginsUnavailable when that is unknown. */
export async function assignedLogin(host: string) {
  if (!process.env.LOGINS_URL) return
  const logins = await readLogins(zAssigned, "GET", "/logins", host)
  if (logins?.length !== 1) return
  return readLogins(zCredential, "POST", `/logins/${encodeURIComponent(logins[0].name)}`, host)
}
