"use client"

import { useEffect } from "react"
import { CircleAlert, CircleCheck, TriangleAlert } from "lucide-react"
import {
  oauthBroadcastChannelName,
  oauthWindowMessageSource,
  parseOAuthPopupMessage,
  type OAuthPopupMessage,
} from "@/lib/mcp-oauth-shared"
import { StateIllustration } from "@/components/state-illustration"
import { Alert, AlertDescription } from "@/components/ui/alert"

type OAuthResultProps = Omit<
  Extract<OAuthPopupMessage, { kind: "result" }>,
  "source" | "kind" | "flowId"
> & {
  flowId?: string
}

export function OAuthResult({ status, flowId, message, warning }: OAuthResultProps) {
  useEffect(() => {
    if (!flowId) return
    const payload = {
      source: oauthWindowMessageSource,
      kind: "result",
      flowId,
      status,
      message,
      warning,
    } satisfies OAuthPopupMessage
    const channel =
      typeof BroadcastChannel !== "undefined"
        ? new BroadcastChannel(oauthBroadcastChannelName)
        : null
    if (channel) {
      channel.onmessage = (event: MessageEvent<unknown>) => {
        const data = parseOAuthPopupMessage(event.data)
        if (data?.kind !== "ack" || data.flowId !== flowId) return
        channel.close()
        window.close()
      }
      channel.postMessage(payload)
    }
    if (window.opener && !window.opener.closed) {
      window.opener.postMessage(payload, window.location.origin)
      if (!channel) window.close()
    }
    return () => channel?.close()
  }, [flowId, status, message, warning])

  const success = status === "success"
  return (
    <>
      <StateIllustration
        icon={success ? CircleCheck : CircleAlert}
        badge={success ? "✓" : "!"}
        className="mt-10"
      />
      <h1 className="mt-8 text-3xl font-semibold tracking-tight text-balance">
        {success ? "Connection complete" : "Connection failed"}
      </h1>
      <p className="mt-4 max-w-sm leading-6 text-balance text-muted-foreground">
        {message ||
          (success ? "You can close this window." : "Start the connection again to retry.")}
      </p>
      {warning ? (
        <Alert variant="warning" className="mt-6 text-left">
          <TriangleAlert aria-hidden="true" />
          <AlertDescription>{warning}</AlertDescription>
        </Alert>
      ) : null}
    </>
  )
}
