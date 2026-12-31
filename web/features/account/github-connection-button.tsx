"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import { useFormStatus } from "react-dom"
import { GitHubIcon } from "@/components/brand-icons"
import { Unplug } from "lucide-react"

export function GitHubConnectionButton({
  connected = false,
  disabled = false,
}: {
  connected?: boolean
  disabled?: boolean
}) {
  const { pending } = useFormStatus()

  return (
    <LoadingButton
      pending={pending}
      pendingLabel={connected ? "Disconnecting..." : "Connecting..."}
      disabled={disabled}
      variant="outline"
      type="submit"
    >
      {connected ? (
        <Unplug data-icon="inline-start" aria-hidden="true" />
      ) : (
        <GitHubIcon data-icon="inline-start" aria-hidden="true" />
      )}
      {connected ? "Disconnect" : "Connect GitHub"}
    </LoadingButton>
  )
}
