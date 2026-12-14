import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import type { BrowserPreset } from "@/lib/gateway/client"
import { Link2, RotateCw, Smartphone, SquareDashed, Unlink2, ZoomIn, ZoomOut } from "lucide-react"
import { BrowserAction } from "./browser-navigation"
import type { TabActions } from "./use-browser"

export function BrowserDevices({
  presets,
  floating,
  setViewportDialog,
  deviceToolbar,
  aspectLocked,
  setAspectLocked,
  fitPanel,
  setFitPanel,
  control,
  busy,
  tab,
  action,
}: TabActions & {
  presets?: BrowserPreset[]
  setViewportDialog: (open: boolean) => void
  deviceToolbar: boolean
  aspectLocked: boolean
  setAspectLocked: (locked: boolean) => void
  fitPanel: boolean
  setFitPanel: (fit: boolean) => void
}) {
  if (!deviceToolbar || !tab || floating) return null

  return (
    <div
      role="toolbar"
      aria-label="Viewport controls"
      className="flex shrink-0 flex-wrap items-center justify-center gap-1 border-b bg-muted/30 p-1.5"
    >
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="sm" disabled={!control || busy}>
            <Smartphone /> Devices
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent className="max-h-80 overflow-auto">
          <DropdownMenuGroup>
            {presets?.map((preset) => (
              <DropdownMenuItem
                key={preset.id}
                onSelect={() => {
                  void action({ operation: "resize", mode: "preset", preset: preset.id })
                }}
              >
                {preset.label}
                <span className="ml-auto text-xs text-muted-foreground">
                  {preset.width} × {preset.height}
                </span>
              </DropdownMenuItem>
            ))}
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <BrowserAction
        label="Set viewport dimensions"
        variant="outline"
        size="sm"
        disabled={!control || busy}
        onClick={() => {
          setViewportDialog(true)
        }}
      >
        <span className="tabular-nums">
          {tab.width} × {tab.height}
        </span>
      </BrowserAction>
      <BrowserAction
        label={aspectLocked ? "Unlock aspect ratio" : "Lock aspect ratio"}
        variant={aspectLocked ? "secondary" : "ghost"}
        size="icon-sm"
        disabled={!control || busy}
        onClick={() => setAspectLocked(!aspectLocked)}
      >
        {aspectLocked ? <Link2 /> : <Unlink2 />}
      </BrowserAction>
      <BrowserAction
        label="Rotate viewport"
        variant="ghost"
        size="icon-sm"
        disabled={!control || busy}
        onClick={() => {
          void action({
            operation: "resize",
            mode: "freeform",
            width: tab.height,
            height: tab.width,
          })
        }}
      >
        <RotateCw />
      </BrowserAction>
      <BrowserAction
        label={fitPanel ? "Stop fitting panel" : "Fit panel automatically"}
        variant={fitPanel ? "secondary" : "ghost"}
        size="icon-sm"
        disabled={!control || busy}
        onClick={() => setFitPanel(!fitPanel)}
      >
        <SquareDashed />
      </BrowserAction>
      <BrowserAction
        label="Zoom out"
        variant="ghost"
        size="icon-sm"
        disabled={!control || busy || tab.zoom <= 0.25}
        onClick={() => void action({ operation: "resize", zoom: Math.max(0.25, tab.zoom - 0.25) })}
      >
        <ZoomOut />
      </BrowserAction>
      <BrowserAction
        label="Reset zoom"
        variant="ghost"
        size="sm"
        disabled={!control || busy}
        onClick={() => void action({ operation: "resize", zoom: 1 })}
      >
        {Math.round(tab.zoom * 100)}%
      </BrowserAction>
      <BrowserAction
        label="Zoom in"
        variant="ghost"
        size="icon-sm"
        disabled={!control || busy || tab.zoom >= 5}
        onClick={() => void action({ operation: "resize", zoom: Math.min(5, tab.zoom + 0.25) })}
      >
        <ZoomIn />
      </BrowserAction>
    </div>
  )
}
