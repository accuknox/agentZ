import { Status, statuses } from "@/components/status"
import type { Credential } from "@/lib/gateway/client"

/**
 * CredentialProgress shows where an encrypted value is. The resource's own status
 * says whether the value it already uses works.
 */
export function CredentialProgress({ credential }: { credential?: Credential }) {
  if (!credential || credential.state === "active") return null
  if (credential.problem) {
    return <Status status="failed" label="Needs attention" message={credential.message} />
  }
  return <Status {...statuses.credential[credential.state]} message={credential.message} />
}
