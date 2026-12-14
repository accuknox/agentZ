import { z } from "zod"
export function httpsURL(label: string, credentialLabel = label) {
  return z
    .url({ abort: true, protocol: /^https$/, error: label + " must be a valid HTTPS URL" })
    .refine((value) => {
      const url = new URL(value)
      return !url.username && !url.password
    }, credentialLabel + " must not include credentials")
}
