import type { GuardrailConnection, GuardrailPolicy } from "@/lib/gateway/client"

type Resource = GuardrailConnection | GuardrailPolicy

/** isPending is false for credentials that need a person, because waiting does not settle them. */
export function isPending(resource: Resource) {
  const credential = "credential" in resource ? resource.credential : undefined
  if (credential?.problem) return false
  return (
    resource.status.state === "Pending" ||
    (credential !== undefined && credential.state !== "active")
  )
}

export function pendingKeys(resources: Resource[]) {
  return resources.filter(isPending).map(({ name, scope }) => `${scope}/${name}`)
}

/** hasSettled reports whether any resource shown as pending no longer is. */
export function hasSettled(shown: string[], latest: Resource[]) {
  const pending = new Set(pendingKeys(latest))
  return shown.some((key) => !pending.has(key))
}
