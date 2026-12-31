"use client"

import {
  queryOptions,
  skipToken,
  useQuery,
  useQueryClient,
  type QueryKey,
} from "@tanstack/react-query"
import type { Credential, CredentialState } from "@/lib/gateway/client"

const dismissed = new Set<CredentialState>(["abandoned", "canceled", "removed", "replaced"])

export function useCredentialStatus(
  target: QueryKey,
  submitted: Credential | undefined,
  read: (credentialId: string, signal: AbortSignal) => Promise<Credential>
) {
  const client = useQueryClient()
  const id = submitted?.id
  const queryKey = [...target, id]
  const query = queryOptions({
    queryKey,
    queryFn: id ? ({ signal }) => read(id, signal) : skipToken,
    initialData: submitted,
    initialDataUpdatedAt: 0,
    enabled: ({ state: { data } }) =>
      Boolean(data && data.state !== "active" && !dismissed.has(data.state)),
    refetchInterval: 2000,
    retry: false,
  })
  const { data: credential, error } = useQuery(query)
  return {
    credential,
    error,
    unresolved: credential !== undefined && !dismissed.has(credential.state),
    recheck: () => client.invalidateQueries({ queryKey }),
  }
}
