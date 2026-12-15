import type { ResourceReference } from "@/lib/gateway/client"

export function resourceKey({ scope, name }: ResourceReference) {
  return JSON.stringify([scope, name])
}

export function resourceOptions(resources: ResourceReference[]) {
  return new Map(resources.map((ref) => [resourceKey(ref), { scope: ref.scope, name: ref.name }]))
}
