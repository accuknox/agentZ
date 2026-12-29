import * as React from "react"
import { hashKey } from "@tanstack/react-query"
import { useCredentialStatus } from "@/features/credentials/use-credential-status"
import {
  useSealedSubmission,
  type SealedActions,
  type SealedInput,
} from "@/features/credentials/use-sealed-submission"
import { browserCall, unwrap, type GatewayScope } from "@/lib/gateway/call"
import {
  cancelInferenceProviderCredential,
  cancelInferenceProviderReplacement,
  getInferenceProvider,
  getInferenceProviderCredential,
  getInferenceProviderReplacement,
  prepareInferenceProviderCredential,
  prepareInferenceProviderReplacement,
  submitInferenceProviderCredential,
  submitInferenceProviderReplacement,
  type Credential,
  type InferenceProvider,
  type InferenceProviderWriteDiscriminatorWritable,
} from "@/lib/gateway/client"
import { toast } from "sonner"
import { refreshProviderList } from "./actions"

/** The provider name is unset while the credential creates the provider. */
export function cancelProviderCredential(
  scope: GatewayScope,
  credentialId: string,
  providerName?: string
) {
  const call = browserCall(scope)
  return providerName
    ? cancelInferenceProviderReplacement({ ...call, path: { credentialId, providerName } })
    : cancelInferenceProviderCredential({ ...call, path: { credentialId } })
}

/** useProviderCredential follows a submitted credential, or the one the provider already waits for. */
export function useProviderCredential(scope: GatewayScope, provider?: InferenceProvider) {
  const updating = Boolean(provider)
  const target = hashKey([scope, provider?.id])
  const [submission, setSubmission] = React.useState<{ target: string; credential: Credential }>()
  const providerName = provider?.id
  const {
    credential: latest,
    error,
    unresolved,
    recheck,
  } = useCredentialStatus(
    ["inferenceCredential", scope, providerName],
    submission?.target === target ? submission.credential : provider?.credential,
    (credentialId, signal) => {
      const call = browserCall(scope, signal)
      return unwrap<Credential>(
        providerName
          ? getInferenceProviderReplacement({ ...call, path: { credentialId, providerName } })
          : getInferenceProviderCredential({ ...call, path: { credentialId } })
      )
    }
  )
  const credential = unresolved ? latest : undefined
  const save = useSealedSubmission<InferenceProviderWriteDiscriminatorWritable>()
  const actions: SealedActions<InferenceProviderWriteDiscriminatorWritable> = {
    async prepare(id, settings) {
      const call = browserCall(scope)
      let resourceVersion = provider?.resource_version
      // Canceling changes the revision without an edit. A real edit stays a conflict.
      if (provider && latest && !credential) {
        const { data: current, error } = await getInferenceProvider({
          ...call,
          path: { providerName: provider.id },
          query: { scope: provider.scope },
        })
        if (error) return { error }
        if (current.updated_at === provider.updated_at) resourceVersion = current.resource_version
      }
      const body = { id, provider: settings, resource_version: resourceVersion }
      const { data, error } = provider
        ? await prepareInferenceProviderReplacement({
            ...call,
            path: { providerName: provider.id },
            body,
          })
        : await prepareInferenceProviderCredential({ ...call, body })
      return error ? { error } : { prepared: data }
    },
    async submit(credentialId, envelope) {
      const call = browserCall(scope)
      const body = { envelope }
      const { data, error } = provider
        ? await submitInferenceProviderReplacement({
            ...call,
            path: { providerName: provider.id, credentialId },
            body,
          })
        : await submitInferenceProviderCredential({ ...call, path: { credentialId }, body })
      return error ? { error } : { credential: data }
    },
  }
  const seal = (input: SealedInput<InferenceProviderWriteDiscriminatorWritable>) =>
    save(actions, input)
  function setSubmitted(submitted: Credential) {
    setSubmission({ target, credential: submitted })
    // The list shows a new provider while it waits.
    if (!provider) void refreshProviderList()
  }
  async function cancel() {
    if (!credential?.can_cancel) return
    const { error } = await cancelProviderCredential(scope, credential.id, provider?.id)
    if (error) toast.error(error.message)
    else await recheck()
  }
  React.useEffect(() => {
    if (!latest) return
    if (latest.state === "active") {
      toast.success(updating ? "Inference provider updated" : "Inference provider created")
      void refreshProviderList()
    } else if (!unresolved) {
      toast.message(latest.message)
    }
  }, [latest, updating, unresolved])
  return { seal, setSubmitted, credential, cancel, error }
}
