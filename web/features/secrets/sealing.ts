import type { FormState } from "@/data/types"
import type { SealedActions } from "@/features/credentials/use-sealed-submission"
import type { PrepareSecretInput } from "./actions"

type Prepare = SealedActions<PrepareSecretInput>["prepare"]
type Submit = SealedActions<PrepareSecretInput>["submit"]

/** What a browser needs to encrypt secrets for agents on the organization's own cluster. */
export type SecretSealing = {
  clusterName: string
  installationId: string
  workspaceId: string
  prepareAction: (agentName: string, ...args: Parameters<Prepare>) => ReturnType<Prepare>
  submitAction: (agentName: string, ...args: Parameters<Submit>) => ReturnType<Submit>
  cancelAction: (agentName: string, state: FormState, formData: FormData) => Promise<FormState>
}

export function secretActions(
  sealing: SecretSealing,
  agentName: string
): SealedActions<PrepareSecretInput> {
  return {
    prepare: (id, input) => sealing.prepareAction(agentName, id, input),
    submit: (id, envelope) => sealing.submitAction(agentName, id, envelope),
  }
}
