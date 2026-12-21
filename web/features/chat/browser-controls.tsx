import { Button } from "@/components/ui/button"
import { Download, Eye, Keyboard, MousePointer2, X } from "lucide-react"
import { toast } from "sonner"
import type { useBrowser } from "./use-browser"

export function BrowserControls({
  fullscreen,
  connected,
  control,
  inControl,
  busy,
  tab,
  clearDownloads,
  downloads,
  download,
  takeOver,
  release,
  keyboard,
  canOperate,
}: ReturnType<typeof useBrowser>) {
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
          className="my-2 flex items-center justify-center gap-2 text-xs text-muted-foreground"
          role="status"
        >
          {recording ||
            (inControl ? (
              <>
                You’re in control
                <Button
                  size="xs"
                  variant="outline"
                  disabled={!canOperate || busy}
                  onClick={release}
                >
                  Return to agent
                </Button>
              </>
            ) : (
              "Another viewer is in control"
            ))}
        </div>
      )}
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
