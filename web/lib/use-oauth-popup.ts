"use client"

import * as React from "react"
import { useRouter } from "next/navigation"
import { toast } from "sonner"
import {
  oauthBroadcastChannelName,
  oauthCancelResultSchema,
  oauthWindowMessageSource,
  parseOAuthPopupMessage,
  type OAuthCancelResult,
  type OAuthPopupMessage,
} from "@/lib/mcp-oauth-shared"

type OAuthPopup = {
  flowId: string
  url: string
}

type OAuthPopupHandlers = {
  onError: (message: string) => void
  onSuccess: (warning?: string) => void
}

type Flow = {
  id: string
  canceled?: Promise<OAuthCancelResult | undefined>
}

const popupFeatures = "popup=yes,width=520,height=760,resizable=yes,scrollbars=yes"

// Together these outlast the gateway's limit for one exchange with a provider.
const cancelDelays = [1000, 2000, 4000, 8000, 15_000, 30_000]

const unresolvedMessage =
  "This sign-in may still finish. Refresh to check before you start it again."

/** Asks until the sign-in has ended. Returns nothing when that stays unknown. */
async function requestCancel(flowId: string) {
  for (const delay of [0, ...cancelDelays]) {
    if (delay) await new Promise((resolve) => setTimeout(resolve, delay))
    try {
      const response = await fetch(`/mcps/oauth/pending?flowId=${encodeURIComponent(flowId)}`, {
        method: "POST",
        keepalive: true,
      })
      if (response.ok) return oauthCancelResultSchema.parse(await response.json())
    } catch {
      // A lost answer is safe to ask for again.
    }
  }
  return undefined
}

function cancelFlow(flow: Flow) {
  flow.canceled ??= requestCancel(flow.id)
  return flow.canceled
}

/** Opens a provider's sign-in. Leaving the page or form that opened it cancels it. */
export function useOAuthPopup(windowNamePrefix: string) {
  const router = useRouter()
  const [flowId, setFlowId] = React.useState<string>()
  const mounted = React.useRef(false)
  const activeFlowRef = React.useRef<Flow | undefined>(undefined)
  const handledFlowIdRef = React.useRef<string | undefined>(undefined)
  const popupRef = React.useRef<Window | null>(null)
  const popupPollRef = React.useRef<number | null>(null)
  const broadcastChannelRef = React.useRef<BroadcastChannel | null>(null)
  const messageHandlerRef = React.useRef<((event: MessageEvent<unknown>) => void) | null>(null)

  const cleanup = React.useCallback(() => {
    const handler = messageHandlerRef.current
    if (handler) {
      window.removeEventListener("message", handler)
      messageHandlerRef.current = null
    }

    broadcastChannelRef.current?.close()
    broadcastChannelRef.current = null

    if (popupPollRef.current !== null) {
      window.clearInterval(popupPollRef.current)
      popupPollRef.current = null
    }

    popupRef.current?.close()
    popupRef.current = null
    activeFlowRef.current = undefined
    setFlowId(undefined)
  }, [])

  const cancel = React.useCallback(async () => {
    const flow = activeFlowRef.current
    cleanup()
    if (!flow) return
    const result = await cancelFlow(flow)
    if (result?.state === "failed") return
    toast.warning(result?.message ?? unresolvedMessage, { description: result?.warning })
    if (result) router.refresh()
  }, [cleanup, router])

  React.useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      void cancel()
    }
  }, [cancel])

  const open = React.useCallback(
    (oauth: OAuthPopup, handlers: OAuthPopupHandlers) => {
      if (!mounted.current || handledFlowIdRef.current === oauth.flowId) {
        return
      }

      void cancel()
      const flow: Flow = { id: oauth.flowId }
      activeFlowRef.current = flow
      handledFlowIdRef.current = oauth.flowId

      function handlePopupMessage(data: unknown) {
        const message = parseOAuthPopupMessage(data)
        if (!message || message.kind !== "result" || message.flowId !== oauth.flowId) {
          return
        }

        const acknowledgement: OAuthPopupMessage = {
          source: oauthWindowMessageSource,
          kind: "ack",
          flowId: message.flowId,
        }
        broadcastChannelRef.current?.postMessage(acknowledgement)
        cleanup()

        if (message.status === "success") {
          handlers.onSuccess(message.warning)
          return
        }
        handlers.onError(message.message)
      }

      function onWindowMessage(event: MessageEvent<unknown>) {
        if (event.origin === window.location.origin) {
          handlePopupMessage(event.data)
        }
      }

      messageHandlerRef.current = onWindowMessage
      window.addEventListener("message", onWindowMessage)

      if (typeof BroadcastChannel !== "undefined") {
        const channel = new BroadcastChannel(oauthBroadcastChannelName)
        channel.onmessage = (event: MessageEvent<unknown>) => {
          handlePopupMessage(event.data)
        }
        broadcastChannelRef.current = channel
      }

      const popup = window.open(oauth.url, `${windowNamePrefix}-${oauth.flowId}`, popupFeatures)
      if (!popup) {
        void cancel()
        handlers.onError("OAuth popup was blocked by the browser. Allow popups and try again.")
        return
      }

      popupRef.current = popup
      setFlowId(oauth.flowId)
      popupPollRef.current = window.setInterval(() => {
        if (!popup.closed) return
        if (popupPollRef.current !== null) window.clearInterval(popupPollRef.current)
        void cancelFlow(flow).then((result) => {
          if (activeFlowRef.current !== flow) return
          cleanup()
          if (result?.state === "completed") {
            handlers.onSuccess(result.warning)
            return
          }
          handlers.onError(result?.message ?? unresolvedMessage)
        })
      }, 400)
    },
    [cancel, cleanup, windowNamePrefix]
  )

  return { flowId, open }
}
