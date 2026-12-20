import { useState } from "react"
import { Button } from "@/components/ui/button"
import { gatewayAuthenticatedFetch, getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { Download, Eye, Keyboard, MousePointer2, X } from "lucide-react"
import { toast } from "sonner"
import type { useBrowser } from "./use-browser"

export function BrowserControls({
  workspaceId,
  viewer,
  fullscreen,
  connected,
  control,
  inControl,
  busy: pending,
  tab,
  clearDownloads,
  downloads,
  endpoint,
  download,
  takeOver,
  release,
  keyboard,
  canOperate,
  action,
}: ReturnType<typeof useBrowser>) {
  const [uploading, setUploading] = useState(false)
  const busy = pending || uploading

  async function upload(files: File[]) {
    if (!files.length || !tab) return
    if (
      files.length > 20 ||
      files.reduce((total, file) => total + file.size, 0) > 90 * 1024 * 1024
    ) {
      toast.error("Choose at most 20 files totalling 90 MiB")
      return
    }
    const form = new FormData()
    for (const file of files) form.append("files", file, file.name)
    setUploading(true)
    try {
      const base = await getGatewayBaseURL()
      const params = new URLSearchParams({ viewer, tabId: tab.id })
      const response = await gatewayAuthenticatedFetch(`${base}${endpoint}?${params}`, {
        method: "PUT",
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        body: form,
      })
      if (!response.ok) toast.error("Upload failed")
    } catch {
      toast.error("Upload failed")
    } finally {
      setUploading(false)
    }
  }

  const human = tab?.owner === "human"
  const recording = tab?.recording && (
    <>
      <span className="size-2 rounded-full bg-destructive" /> Recording
    </>
  )
  const StatusIcon = control ? MousePointer2 : Eye
  let status = "Watching"
  if (human) status = control ? "In control" : "Another viewer is in control"

  return (
    <>
      {!fullscreen && (recording || (human && connected)) && (
        <div
          className="my-2 flex items-center justify-center gap-1 text-xs text-muted-foreground"
          role="status"
        >
          {recording || (inControl ? "You’re in control" : "In use")}
        </div>
      )}
      {tab?.fileChooser && control ? (
        <div className="flex shrink-0 items-center gap-2 border-t p-3">
          <label className="min-w-0 flex-1 text-xs">
            {uploading ? "Uploading…" : "Choose a file"}
            <input
              type="file"
              disabled={busy}
              multiple
              onChange={(event) => {
                void upload(Array.from(event.currentTarget.files ?? []))
                event.currentTarget.value = ""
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
      {downloads.length > 0 ? (
        <div aria-label="Downloads" className="flex shrink-0 items-center border-t">
          <div className="flex max-h-24 min-w-0 flex-1 flex-wrap gap-1 overflow-auto p-2">
            {downloads.map((file) => (
              <Button
                key={file.id}
                aria-label={`Download ${file.fileName}`}
                variant="ghost"
                size="sm"
                onClick={() =>
                  void download(file).catch(() => toast.error("Browser download is unavailable"))
                }
              >
                <Download />
                <span className="max-w-48 truncate">{file.fileName}</span>
              </Button>
            ))}
          </div>
          <Button
            aria-label="Close downloads"
            variant="ghost"
            size="icon-sm"
            className="m-2"
            onClick={clearDownloads}
          >
            <X />
          </Button>
        </div>
      ) : null}
      {fullscreen && tab && connected && (
        <footer className="mx-auto mt-2 flex shrink-0 items-center gap-1 rounded-lg bg-popover p-1 text-popover-foreground shadow-sm ring-1 ring-border">
          <span
            className="flex min-w-24 items-center justify-center gap-1.5 px-2 text-xs"
            role="status"
          >
            {recording || (
              <>
                <StatusIcon className="size-4" /> {status}
              </>
            )}
          </span>
          {control && (
            <Button
              aria-label="Keyboard"
              size="icon-sm"
              variant="ghost"
              className="pointer-fine:hidden"
              onClick={keyboard}
            >
              <Keyboard />
            </Button>
          )}
          {(control || !human) && (
            <Button
              size="sm"
              className="min-w-28 bg-foreground text-background hover:bg-foreground/90"
              disabled={!canOperate || busy}
              onClick={control ? release : takeOver}
            >
              {control ? "Return to agent" : "Take control"}
            </Button>
          )}
        </footer>
      )}
    </>
  )
}
