import { lazy, useEffect, useState } from "react"
import { useRouter } from "next/navigation"
import { ArrowUpRight, ScanLine } from "lucide-react"
import { toast } from "sonner"
import { LoadingButton } from "@/components/interior/loading-button"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field"
import { SheetBody } from "@/components/ui/sheet"
import type { APIKeyRow } from "@/data/api-key.queries"
import { CopyField } from "./fields"
import { pairingCountdown } from "./pairing-countdown"

function InstallOpenCodeMobile() {
  return (
    <Field>
      <FieldLabel>1. Install OpenCode</FieldLabel>
      <div className="flex flex-wrap gap-2">
        <Button variant="outline" asChild>
          <a
            href="https://apps.apple.com/app/opencode/id6788226734"
            target="_blank"
            rel="noreferrer"
          >
            App Store
            <ArrowUpRight aria-hidden data-icon="inline-end" />
          </a>
        </Button>
        <Button variant="outline" asChild>
          <a
            href="https://play.google.com/store/apps/details?id=ai.opencode.mobilecode"
            target="_blank"
            rel="noreferrer"
          >
            Google Play
            <ArrowUpRight aria-hidden data-icon="inline-end" />
          </a>
        </Button>
      </div>
    </Field>
  )
}

export function MobileKeySetup({ mobileURL, agentName }: { mobileURL: string; agentName: string }) {
  return (
    <>
      <InstallOpenCodeMobile />
      <Field>
        <FieldLabel>2. Add the server</FieldLabel>
        <FieldDescription>Tap Add server. The username selects the Agent.</FieldDescription>
        <FieldGroup className="gap-3">
          <CopyField id="opencode-server" label="Server URL" value={mobileURL} />
          <CopyField id="opencode-username" label="Username" value={agentName} />
          <Field>
            <FieldLabel>Password</FieldLabel>
            <FieldDescription>Use the API key you saved when you created it.</FieldDescription>
          </Field>
        </FieldGroup>
      </Field>
    </>
  )
}

export type Pairing = { url: string; name: string; startedAt: number }

const PairingCode = lazy(() => import("react-qr-code"))

export function MobilePairing({
  pairing: { url, name, startedAt },
  keys,
  pending,
  onRenew,
  onClose,
}: {
  pairing: Pairing
  keys: APIKeyRow[]
  pending: boolean
  onRenew: () => void
  onClose: () => void
}) {
  const router = useRouter()
  const [knownIDs] = useState(() => new Set(keys.map((key) => key.id)))
  const [countdown, setCountdown] = useState(() => pairingCountdown(startedAt, Date.now()))

  useEffect(() => {
    let lastRefresh = Date.now()
    const timer = window.setInterval(() => {
      const now = Date.now()
      const remaining = pairingCountdown(startedAt, now)
      setCountdown(remaining)
      if (!remaining) window.clearInterval(timer)
      if (!remaining || (!document.hidden && now - lastRefresh >= 5000)) {
        lastRefresh = now
        router.refresh()
      }
    }, 1000)
    return () => window.clearInterval(timer)
  }, [router, startedAt])

  useEffect(() => {
    if (
      keys.some((key) => key.name === name && key.targets.length === 1 && !knownIDs.has(key.id))
    ) {
      toast.success(`${name} connected`)
      onClose()
    }
  }, [keys, knownIDs, name, onClose])

  return (
    <SheetBody>
      <FieldGroup>
        <InstallOpenCodeMobile />
        <Field>
          <FieldLabel>2. Scan this code</FieldLabel>
          <div className="flex flex-col items-center gap-5 rounded-lg border-2 border-dashed border-muted-foreground/50 p-4 sm:flex-row">
            {countdown ? (
              <>
                <div className="rounded-md bg-white p-4 shadow-xs ring-1 ring-border">
                  <PairingCode size={148} value={url} title="OpenCode pairing code" />
                </div>
                <div className="flex min-w-0 flex-col gap-2 text-sm">
                  <span className="flex items-center gap-2 font-medium">
                    <ScanLine aria-hidden className="size-4 text-muted-foreground" />
                    Waiting for your phone
                  </span>
                  <span className="text-muted-foreground">Tap Add server, then Scan QR code.</span>
                  <span className="text-xs text-muted-foreground tabular-nums">
                    Expires in {countdown}
                  </span>
                </div>
              </>
            ) : (
              <>
                <span role="status">This code has expired.</span>
                <LoadingButton pending={pending} onClick={onRenew}>
                  <ScanLine data-icon="inline-start" />
                  Show a new code
                </LoadingButton>
              </>
            )}
          </div>
        </Field>
      </FieldGroup>
    </SheetBody>
  )
}
