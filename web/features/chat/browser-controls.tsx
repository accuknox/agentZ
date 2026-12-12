import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { gatewayAuthenticatedFetch, getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import type { BrowserArtifact, BrowserInput, BrowserProfile } from "@/lib/gateway/client"
import {
  Camera,
  Circle,
  Download,
  Hand,
  MousePointerClick,
  ScanLine,
  Square,
  X,
} from "lucide-react"
import type { RefObject } from "react"
import { toast } from "sonner"
import { BrowserAction } from "./browser-navigation"
import type { ProfileActions, ProfileDialog, TabActions } from "./use-browser"

export function BrowserControls({
  workspaceId,
  floating,
  viewer,
  viewportDialog,
  setViewportDialog,
  viewportWidth,
  viewportHeight,
  connected,
  hasFrame,
  aspectLocked,
  picking,
  setPicking,
  control,
  profileDialog,
  setProfileDialog,
  profileName,
  setProfileName,
  busy,
  canvas,
  profile,
  tab,
  clearDownloads,
  downloads,
  endpoint,
  download,
  send,
  action,
  addContext,
  activeProfile,
  status,
}: TabActions &
  ProfileActions & {
    workspaceId: string
    viewer: string
    viewportDialog: boolean
    setViewportDialog: (open: boolean) => void
    viewportWidth: RefObject<HTMLInputElement | null>
    viewportHeight: RefObject<HTMLInputElement | null>
    connected: boolean
    hasFrame: boolean
    aspectLocked: boolean
    picking: boolean
    setPicking: (picking: boolean) => void
    profileDialog: ProfileDialog
    profileName: string
    canvas: RefObject<HTMLCanvasElement | null>
    clearDownloads: () => void
    downloads: BrowserArtifact[]
    endpoint: string
    download: (file: BrowserArtifact) => Promise<void>
    send: (input: BrowserInput) => void
    addContext: (text: string, message: string) => Promise<void>
    activeProfile?: BrowserProfile
    status: string
  }) {
  const tabId = tab?.id
  return (
    <>
      {tab?.fileChooser && control ? (
        <div className="flex shrink-0 items-center gap-2 border-t p-3">
          <label className="min-w-0 flex-1 text-xs">
            Choose a file
            <input
              type="file"
              multiple
              onChange={(event) => {
                const files = event.target.files
                if (!files?.length) return
                if (
                  files.length > 20 ||
                  Array.from(files).reduce((bytes, file) => bytes + file.size, 0) > 50_000_000
                ) {
                  toast.error("Choose at most 20 files totalling 50 MB")
                  return
                }
                const form = new FormData()
                for (const file of files) form.append("files", file, file.name)
                // Reset after capturing the files so the same selection can retry.
                event.currentTarget.value = ""
                void getGatewayBaseURL()
                  .then((base) =>
                    gatewayAuthenticatedFetch(
                      `${base}${endpoint}?${new URLSearchParams({ viewer, tabId: tabId ?? "" })}`,
                      {
                        method: "PUT",
                        headers: {
                          "X-AgentZ-Workspace-ID": workspaceId,
                        },
                        body: form,
                      }
                    )
                  )
                  .then((response) => {
                    if (!response.ok) toast.error("Upload failed")
                  })
                  .catch(() => toast.error("Upload failed"))
              }}
            />
          </label>
          <Button
            variant="outline"
            size="sm"
            disabled={busy}
            onClick={() => void action({ operation: "upload", paths: [] })}
          >
            Cancel upload
          </Button>
        </div>
      ) : null}
      {downloads.length > 0 && !floating ? (
        <div aria-label="Downloads" className="flex shrink-0 items-center border-t">
          <div className="flex max-h-24 min-w-0 flex-1 flex-wrap gap-1 overflow-auto p-2">
            {downloads.map((file) => (
              <BrowserAction
                key={file.id}
                label={`Download ${file.fileName}`}
                variant="ghost"
                size="sm"
                onClick={() =>
                  void download(file).catch(() => toast.error("Browser download is unavailable"))
                }
              >
                <Download />
                <span className="max-w-48 truncate">{file.fileName}</span>
              </BrowserAction>
            ))}
          </div>
          <BrowserAction
            label="Close downloads"
            variant="ghost"
            size="icon-sm"
            className="m-2"
            onClick={clearDownloads}
          >
            <X />
          </BrowserAction>
        </div>
      ) : null}
      {tab ? (
        <footer
          className={
            floating
              ? "absolute inset-x-2 bottom-2 z-10 flex items-center gap-1 rounded-lg border bg-background/95 p-1 text-xs text-muted-foreground opacity-0 shadow-sm group-focus-within/browser:opacity-100 group-hover/browser:opacity-100 pointer-coarse:opacity-100"
              : "flex shrink-0 items-center gap-0.5 border-t px-2 py-1 text-xs text-muted-foreground"
          }
        >
          <span className="mr-auto flex min-w-0 items-center gap-1.5" role="status">
            {connected ? (
              <span className="truncate">
                {picking && control ? "Click an element to add it to chat" : status}
              </span>
            ) : null}
            {!floating && activeProfile && connected && !picking ? (
              <span
                className="truncate border-l pl-1.5"
                title="Browser profile shared with this agent"
              >
                {activeProfile.name}
              </span>
            ) : null}
            {tab?.recording ? (
              <span className="flex items-center gap-1 text-destructive">
                <Circle className="size-2 fill-current" /> Recording
              </span>
            ) : null}
          </span>
          <div className={floating ? "hidden" : "contents"}>
            <BrowserAction
              label={picking ? "Cancel element selection" : "Select element for chat"}
              size="icon-sm"
              variant={picking ? "secondary" : "ghost"}
              disabled={!control || !hasFrame || busy}
              onClick={() => setPicking(!picking)}
            >
              <MousePointerClick />
            </BrowserAction>
            <BrowserAction
              label="Add screenshot to chat"
              size="icon-sm"
              variant="ghost"
              disabled={!tabId || !connected || !hasFrame}
              onClick={() =>
                void addContext(`Browser screenshot: ${tab.url}`, "Screenshot added to chat")
              }
            >
              <ScanLine />
            </BrowserAction>
            <BrowserAction
              label="Save screenshot"
              size="icon-sm"
              variant="ghost"
              disabled={!tabId || busy || !hasFrame || !connected}
              onClick={() => void action({ operation: "snapshot", save: true })}
            >
              <Camera />
            </BrowserAction>
            <BrowserAction
              label={tab?.recording ? "Stop recording" : "Start recording"}
              size="icon-sm"
              variant="ghost"
              disabled={!tabId || !control || busy}
              onClick={() =>
                void action({ operation: tab?.recording ? "recordingStop" : "recordingStart" })
              }
            >
              {tab?.recording ? <Square className="text-destructive" /> : <Circle />}
            </BrowserAction>
          </div>
          <BrowserAction
            label={control ? "Return control" : "Take control"}
            size="xs"
            variant={control ? "ghost" : "outline"}
            disabled={!connected || (!control && tab?.owner === "human")}
            onClick={() => {
              send({ type: control ? "releaseControl" : "takeControl" })
              canvas.current?.focus()
            }}
          >
            <Hand />
            {control ? "Return control" : "Take control"}
          </BrowserAction>
        </footer>
      ) : null}
      <Dialog open={viewportDialog} onOpenChange={setViewportDialog}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Browser viewport</DialogTitle>
          </DialogHeader>
          <form
            onSubmit={(event) => {
              event.preventDefault()
              if (!control || busy) return
              void action({
                operation: "resize",
                mode: "freeform",
                width: viewportWidth.current?.valueAsNumber,
                height: viewportHeight.current?.valueAsNumber,
              }).then((result) => {
                if (result) setViewportDialog(false)
              })
            }}
          >
            <div className="flex gap-3">
              {(["width", "height"] as const).map((axis) => {
                const width = axis === "width"
                const other = width ? "height" : "width"
                const sibling = width ? viewportHeight : viewportWidth
                return (
                  <label key={axis} className="text-sm">
                    {width ? "Width" : "Height"}
                    <Input
                      ref={width ? viewportWidth : viewportHeight}
                      type="number"
                      min={240}
                      max={3840}
                      defaultValue={tab?.[axis] ?? (width ? 1280 : 800)}
                      onChange={(event) => {
                        if (aspectLocked && tab && sibling.current && event.target.valueAsNumber)
                          sibling.current.valueAsNumber = Math.round(
                            (event.target.valueAsNumber * tab[other]) / tab[axis]
                          )
                      }}
                      disabled={!control || busy}
                      required
                    />
                  </label>
                )
              })}
            </div>
            <DialogFooter className="mt-4">
              <Button type="submit" disabled={!control || busy}>
                Resize
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
      <Dialog
        open={profileDialog !== null}
        onOpenChange={(open) => {
          if (!open) setProfileDialog(null)
        }}
      >
        <DialogContent showCloseButton={false}>
          <DialogHeader>
            <DialogTitle>
              {profileDialog === "rename" ? "Rename browser profile" : "New browser profile"}
            </DialogTitle>
          </DialogHeader>
          <form
            onSubmit={(event) => {
              event.preventDefault()
              void action({
                operation: profileDialog === "rename" ? "renameProfile" : "createProfile",
                profileId: profile,
                name: profileName,
              }).then((result) => {
                if (result) setProfileDialog(null)
              })
            }}
          >
            <Input
              aria-label="Profile name"
              value={profileName}
              onChange={(event) => setProfileName(event.target.value)}
              maxLength={48}
              autoFocus
            />
            <p className="my-3 text-sm text-muted-foreground">
              This profile and its website logins are shared with everyone using the agent.
            </p>
            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setProfileDialog(null)}>
                Cancel
              </Button>
              <Button type="submit" disabled={busy || !profileName.trim()}>
                Save profile
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    </>
  )
}
