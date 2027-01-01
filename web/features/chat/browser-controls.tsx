import { useState, type ReactNode } from "react"
import {
  ClipboardPaste,
  Copy,
  Download,
  Keyboard,
  LockKeyhole,
  MousePointer2,
  Square,
  SquareMousePointer,
  type LucideIcon,
} from "lucide-react"
import { toast } from "sonner"
import { LoadingButton } from "@/components/interior/loading-button"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { formatByteSize } from "@/lib/format"
import type { BrowserArtifact } from "@/lib/gateway/client"
import { siteName } from "./browser-navigation"
import { useBrowserSession, type BrowserSession } from "./browser-session"

export function LiveDot() {
  return (
    <span
      aria-hidden
      className="size-1.5 shrink-0 rounded-full bg-success motion-safe:animate-pulse"
    />
  )
}

export function RecordingDot() {
  return <span aria-hidden className="size-1.5 shrink-0 rounded-full bg-destructive" />
}

export function StopRecording() {
  const { isRecording, savingRecording, stopRecording } = useBrowserSession()
  if (!isRecording) return null
  return (
    <LoadingButton
      size="sm"
      variant="outline"
      aria-label={savingRecording ? "Saving recording" : "Stop recording"}
      pending={savingRecording}
      pendingLabel="Saving"
      onClick={() => void stopRecording()}
    >
      <Square className="fill-current" /> Stop
    </LoadingButton>
  )
}

export function DownloadFile({ file }: { file: BrowserArtifact }) {
  const { download } = useBrowserSession()
  const [pending, setPending] = useState(false)
  return (
    <Button
      aria-label={`Download ${file.fileName}`}
      aria-busy={pending || undefined}
      variant="ghost"
      size="sm"
      className="max-w-full"
      disabled={pending}
      onClick={() => {
        setPending(true)
        void download(file).finally(() => setPending(false))
      }}
    >
      {pending ? <Spinner /> : <Download />}
      <span className="max-w-48 truncate">{file.fileName}</span>
      <span className="text-muted-foreground tabular-nums">{formatByteSize(file.sizeBytes)}</span>
    </Button>
  )
}

/** Names who has the page, the way the card and the panel both describe it. */
export function browserStatus({
  tab,
  isPrivate,
  controlling,
  activity,
  agentName,
}: Pick<BrowserSession, "tab" | "isPrivate" | "controlling" | "activity" | "agentName">): {
  icon: LucideIcon
  title: string
  detail: string
} {
  const site = siteName(tab?.url)
  const paused = activity ? `${agentName} is paused` : ""
  if (isPrivate)
    return { icon: LockKeyhole, title: "Someone else is in control", detail: paused || "Private" }
  if (controlling && tab?.login)
    return { icon: LockKeyhole, title: "Sign in to continue", detail: siteName(tab.login.origin) }
  if (controlling)
    return {
      icon: LockKeyhole,
      title: "You’re in control",
      detail: paused || "Your activity is private",
    }
  if (tab?.needsHelp)
    return { icon: LockKeyhole, title: "Sign in to continue", detail: site || paused }
  // An untitled page reports its address, which is already shown.
  const named = tab?.title && tab.title !== "New tab" && !tab.title.includes(site || "://")
  const page = named ? tab.title : undefined
  return {
    icon: SquareMousePointer,
    title: activity?.progress ?? page ?? activity?.step ?? "Browser",
    detail: site,
  }
}

export function BrowserStatus() {
  const { tab, isPrivate, controlling, connected, activity, isRecording } = useBrowserSession()
  let status: ReactNode
  if (isPrivate || controlling)
    status = (
      <span className="flex items-center gap-1.5 text-primary">
        <LockKeyhole className="size-3.5" /> Private
      </span>
    )
  else if (isRecording)
    status = (
      <>
        <RecordingDot /> Recording
      </>
    )
  else if (tab?.needsHelp) status = "Paused"
  else if (tab && connected) status = <>{activity ? <LiveDot /> : null} Watching</>
  if (!status) return null
  return (
    <span
      role="status"
      className="flex items-center gap-1.5 border-l pl-2.5 text-[13px] text-muted-foreground"
    >
      {status}
    </span>
  )
}

function TouchTools() {
  const { textInput, send } = useBrowserSession()
  return (
    <div className="flex items-center pointer-fine:hidden">
      <Button
        aria-label="Show keyboard"
        size="icon"
        variant="ghost"
        onClick={() => textInput.current?.focus({ preventScroll: true })}
      >
        <Keyboard />
      </Button>
      <Button
        aria-label="Copy selection"
        size="icon"
        variant="ghost"
        onClick={() => send({ type: "copy" })}
      >
        <Copy />
      </Button>
      <Button
        aria-label="Paste"
        size="icon"
        variant="ghost"
        onClick={() =>
          void navigator.clipboard
            .readText()
            .then((text) => text && send({ type: "text", text }))
            .catch(() => toast.error("Clipboard access was denied"))
        }
      >
        <ClipboardPaste />
      </Button>
    </div>
  )
}

export function BrowserControls() {
  const session = useBrowserSession()
  const { tab, isPrivate, controlling, canOperate, busy, compact, following, agentTab } = session
  if (!tab && !isPrivate) return null
  const { icon: Icon, title, ...status } = browserStatus(session)
  const watching = !isPrivate && !controlling && !tab?.needsHelp
  // The address bar names the site, so this line says what the agent is doing.
  const step = session.activity?.step
  let { detail } = status
  if (watching) detail = step && step !== title ? step : ""
  const release = async (share?: boolean) => {
    // On a phone the page covers the chat, so handing it back returns there.
    if ((await session.returnControl(share)) && compact) session.closePanel()
  }
  let actions: ReactNode = null
  if (isPrivate) actions = null
  else if (controlling)
    actions = (
      <>
        {canOperate ? <TouchTools /> : null}
        {tab?.login && tab.login.kind !== "manual" ? (
          <Button variant="outline" onClick={session.closePanel}>
            Back to sign-in
          </Button>
        ) : null}
        {tab?.manual ? (
          <Button
            variant="outline"
            disabled={busy}
            title={`Keep this page to yourself and let ${session.agentName} continue`}
            onClick={() => void release()}
          >
            Keep private
          </Button>
        ) : null}
        <Button disabled={busy} onClick={() => void release(tab?.manual)}>
          {tab?.manual ? "Share page" : "Return to agent"}
        </Button>
      </>
    )
  else
    actions = (
      <>
        {!following && agentTab ? (
          <Button variant="outline" onClick={session.follow}>
            Follow agent
          </Button>
        ) : null}
        <Button
          className="bg-foreground text-background hover:bg-foreground/90"
          disabled={!canOperate || busy}
          onClick={() => void session.takeControl()}
        >
          <MousePointer2 /> {tab?.needsHelp ? "Sign in" : "Take control"}
        </Button>
      </>
    )
  return (
    <footer className="flex shrink-0 items-center gap-2 border-t px-4 py-3">
      <Icon aria-hidden className="size-4 shrink-0 text-muted-foreground @max-sm:hidden" />
      <div className="min-w-0 flex-1">
        <p className="truncate text-sm font-medium">{title}</p>
        {detail ? <p className="truncate text-xs text-muted-foreground">{detail}</p> : null}
      </div>
      {actions}
    </footer>
  )
}
