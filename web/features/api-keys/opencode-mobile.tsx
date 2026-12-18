import { lazy, useEffect, useState } from "react"
import { useRouter } from "next/navigation"
import { ArrowUpRight, ScanLine } from "lucide-react"
import { toast } from "sonner"
import { LoadingButton } from "@/components/interior/loading-button"
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field"
import { SheetBody } from "@/components/ui/sheet"
import { openCodePairingMinutes } from "@/lib/api-key-config"
import { CopyField } from "./fields"
import { openCodePairingRedeemedAction } from "./pairing"

const stores = {
  "App Store": "https://apps.apple.com/app/opencode/id6788226734",
  "Google Play": "https://play.google.com/store/apps/details?id=ai.opencode.mobilecode",
}

function InstallOpenCodeMobile() {
  return (
    <Field>
      <FieldLabel>1. Install OpenCode</FieldLabel>
      <div className="flex flex-wrap gap-4">
        {Object.entries(stores).map(([name, href]) => (
          <a
            key={name}
            className="inline-flex items-center gap-1 text-sm text-primary underline-offset-4 hover:underline"
            href={href}
            target="_blank"
            rel="noreferrer"
          >
            {name}
            <ArrowUpRight aria-hidden className="size-4" />
          </a>
        ))}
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
            <FieldDescription>
              An API key that reaches this Agent. Phones paired by QR code already have one.
            </FieldDescription>
          </Field>
        </FieldGroup>
      </Field>
    </>
  )
}

export type Pairing = { code: string; url: string; name: string; startedAt: number }

const PairingCode = lazy(() => import("react-qr-code"))

export function MobilePairing({
  pairing: { code, url, name, startedAt },
  pending,
  onRenew,
  onClose,
}: {
  pairing: Pairing
  pending: boolean
  onRenew: () => void
  onClose: () => void
}) {
  const router = useRouter()
  const deadline = startedAt + openCodePairingMinutes * 60_000
  const [seconds, setSeconds] = useState(() => Math.ceil((deadline - Date.now()) / 1000))

  useEffect(() => {
    let checking = false
    let closed = false
    const timer = window.setInterval(() => {
      const left = Math.ceil((deadline - Date.now()) / 1000)
      setSeconds(left)
      if (left <= 0) window.clearInterval(timer)
      if (checking || document.hidden || left % 2 !== 0) return

      checking = true
      openCodePairingRedeemedAction(code)
        .then((redeemed) => {
          if (!redeemed || closed) return
          window.clearInterval(timer)
          toast.success(`${name} connected`)
          router.refresh()
          onClose()
        })
        .catch(() => {})
        .finally(() => {
          checking = false
        })
    }, 1000)
    return () => {
      closed = true
      window.clearInterval(timer)
    }
  }, [code, deadline, name, onClose, router])

  return (
    <SheetBody>
      <FieldGroup>
        <InstallOpenCodeMobile />
        <Field>
          <FieldLabel>2. Scan this code</FieldLabel>
          <div className="flex flex-col items-center gap-5 sm:flex-row">
            {seconds > 0 ? (
              <>
                <div className="bg-white p-4">
                  <PairingCode size={148} value={url} title="OpenCode pairing code" />
                </div>
                <div className="flex min-w-0 flex-col gap-2 text-sm">
                  <span className="flex items-center gap-2 font-medium">
                    <ScanLine aria-hidden className="size-4 text-muted-foreground" />
                    Waiting for your phone
                  </span>
                  <span className="text-muted-foreground">Tap Add server, then Scan QR code.</span>
                  <span className="text-xs text-muted-foreground tabular-nums">
                    Expires in {Math.floor(seconds / 60)}:{String(seconds % 60).padStart(2, "0")}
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
