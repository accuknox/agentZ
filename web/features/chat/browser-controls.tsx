import { useState } from "react"
import {
  ClipboardPaste,
  Copy,
  Download,
  Keyboard,
  LogIn,
  MousePointer2,
  MousePointer2Off,
  Square,
} from "lucide-react"
import { toast } from "sonner"
import { LoadingButton } from "@/components/interior/loading-button"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { formatByteSize } from "@/lib/format"
import type { BrowserArtifact } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"
import { signInStep } from "@/features/transcript/timeline"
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

export function privateStatus({ tab, activity }: Pick<BrowserSession, "tab" | "activity">) {
  if (tab?.controlledElsewhere) return "You have control in another window"
  // The page is also hidden while a saved login is entered for the agent.
  return activity?.step === signInStep ? signInStep : "Someone else has control"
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

/** Says who has the page, beside the one button that changes it. */
export function BrowserControl() {
  const session = useBrowserSession()
  const { tab, isPrivate, controlling, canOperate, switching, compact, isRecording } = session
  if (!tab) return null
  let status = session.activity ? "Agent has control" : "Watching"
  if (isRecording) status = "Recording"
  if (tab.needsHelp) status = "Sign in to continue"
  if (controlling) status = "You have control"
  if (isPrivate) status = privateStatus(session)
  let [Icon, label] = [MousePointer2, "Take control"]
  if (tab.needsHelp) [Icon, label] = [LogIn, "Sign in"]
  if (controlling) [Icon, label] = [MousePointer2Off, "Release control"]
  const release = async () => {
    // On a phone the page covers the chat, so releasing it goes back there.
    if ((await session.releaseControl()) && compact) session.closePanel()
  }
  return (
    <div
      className={cn(
        "flex shrink-0 items-center gap-1.5 bg-background px-3",
        compact ? "border-t py-2" : "border-b pb-2"
      )}
    >
      <span
        role="status"
        className="mr-auto flex items-center gap-1.5 text-xs text-muted-foreground"
      >
        {isRecording && !controlling ? <RecordingDot /> : null}
        {status}
      </span>
      {controlling ? null : <StopRecording />}
      {controlling && canOperate ? <TouchTools /> : null}
      <Button
        size={compact ? "default" : "sm"}
        // The other button takes this place at once. Ignore a second press meant for the first.
        disabled={Boolean(switching) || (!controlling && !canOperate && !tab.controlledElsewhere)}
        className={cn("disabled:opacity-100", isPrivate && !tab.controlledElsewhere && "invisible")}
        onClick={() => void (controlling ? release() : session.takeControl())}
      >
        <Icon /> {label}
      </Button>
    </div>
  )
}
