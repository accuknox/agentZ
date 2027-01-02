import { calculateJwkThumbprint, CompactEncrypt, importJWK } from "jose"
import * as z from "zod"
import type { CredentialPurpose, PreparedCredential } from "@/lib/gateway/client"

const envelopeLimit = 1024 * 1024
// 3072 bits in unpadded base64url.
const modulusLength = 512

/** SealError has a message that is safe to show. It never contains the credential. */
export class SealError extends Error {
  override name = "SealError"
}

// Strict, so a private or remotely referenced key is refused.
const recipientKeySchema = z.strictObject({
  alg: z.literal("RSA-OAEP-256"),
  e: z.string().min(1),
  kid: z.string(),
  kty: z.literal("RSA"),
  n: z.string().length(modulusLength),
  use: z.literal("enc"),
})

const descriptorSchema = z.looseObject({
  configuration: z.record(z.string(), z.unknown()),
  installation: z.string(),
  key_id: z.string(),
  kind: z.string(),
  operation: z.string(),
  purpose: z.string(),
  workspace: z.string().optional(),
})

export type ExpectedCredential = {
  kind: string
  purpose: CredentialPurpose
  /** The cluster the form names. */
  installationId: string
  /** Unset for organization resources. */
  workspaceId?: string
  /** Every setting the form shows. Each must match what was authorized. */
  configuration: Record<string, unknown>
  /** OAuth settings the form shows. Discovery may have added ones it left empty. */
  oauth?: Record<string, unknown>
}

/**
 * sealCredential encrypts a credential for one cluster, after checking that the
 * authorized request is the one the form shows. Only the result may leave the browser.
 */
export async function sealCredential({
  credential,
  expected,
  prepared,
}: {
  credential: unknown
  expected: ExpectedCredential
  prepared: PreparedCredential
}): Promise<string> {
  if (!globalThis.crypto?.subtle) {
    throw new SealError(
      "Open this page over HTTPS to save credentials. This page cannot encrypt them."
    )
  }

  const key = recipientKeySchema.safeParse(prepared.encryption_key)
  const trusted =
    key.success &&
    key.data.kid === prepared.fingerprint &&
    (await calculateJwkThumbprint(key.data, "sha256")) === prepared.fingerprint
  if (!trusted) {
    throw new SealError("The cluster's encryption key could not be verified. Nothing was sent.")
  }

  const authorized = readDescriptor(prepared.descriptor)
  const matches =
    authorized?.operation === prepared.id &&
    authorized.key_id === prepared.fingerprint &&
    authorized.kind === expected.kind &&
    authorized.purpose === expected.purpose &&
    authorized.installation === expected.installationId &&
    authorized.workspace === expected.workspaceId &&
    Object.entries(expected.configuration).every(([name, value]) =>
      sameJSON(authorized.configuration[name], value)
    ) &&
    Object.entries(expected.oauth ?? {}).every(
      ([name, value]) =>
        value === undefined || sameJSON(readObject(authorized.configuration.oauth)[name], value)
    )
  if (!matches) {
    throw new SealError("The authorized settings differ from those in this form. Nothing was sent.")
  }

  const plaintext = new TextEncoder().encode(
    JSON.stringify({ credential, descriptor: prepared.descriptor })
  )
  // Checked first, so an oversized value is never encrypted. Base64url adds a third.
  if (plaintext.byteLength > (envelopeLimit * 3) / 4 - 1024) {
    throw new SealError("This credential is too large to save.")
  }
  try {
    return await new CompactEncrypt(plaintext)
      .setProtectedHeader({
        alg: "RSA-OAEP-256",
        enc: "A256GCM",
        kid: prepared.fingerprint,
        typ: "agentz-credential-v1+jwe",
      })
      .encrypt(await importJWK(key.data, "RSA-OAEP-256"))
  } catch {
    throw new SealError("Your browser could not encrypt this credential. Nothing was sent.")
  }
}

function readDescriptor(encoded: string) {
  try {
    const bytes = Uint8Array.from(atob(encoded), (char) => char.charCodeAt(0))
    return descriptorSchema.safeParse(JSON.parse(new TextDecoder().decode(bytes))).data
  } catch {
    return undefined
  }
}

function readObject(value: unknown): Record<string, unknown> {
  return z.record(z.string(), z.unknown()).safeParse(value).data ?? {}
}

function sameJSON(a: unknown, b: unknown): boolean {
  if (Array.isArray(a) && Array.isArray(b)) {
    return a.length === b.length && a.every((item, index) => sameJSON(item, b[index]))
  }
  if (a && b && typeof a === "object" && typeof b === "object") {
    const left = Object.entries(a)
    const right = new Map(Object.entries(b))
    return left.length === right.size && left.every(([key, item]) => sameJSON(item, right.get(key)))
  }
  return a === b
}
