import { createHmac } from "node:crypto"
import { getEnv } from "@/lib/env"

export function hashAPIKey(secret: string): string {
  return createHmac("sha256", getEnv().AGENTZ_API_KEY_PEPPER)
    .update(secret, "utf8")
    .digest("base64url")
}
