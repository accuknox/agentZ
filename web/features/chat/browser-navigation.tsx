import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import type { BrowserProfile, BrowserTab } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"
import {
  ArrowLeft,
  ArrowRight,
  Check,
  CircleUserRound,
  Circle,
  Square,
  Cookie,
  Eraser,
  ExternalLink,
  Globe,
  Monitor,
  Moon,
  MoreHorizontal,
  PanelTop,
  Pencil,
  Plus,
  RefreshCw,
  RotateCcw,
  Sun,
  Trash2,
  Users,
  VenetianMask,
  X,
} from "lucide-react"
import type { RefObject } from "react"
import { type ComponentProps } from "react"
import { toast } from "sonner"
import type { ProfileActions, TabActions } from "./use-browser"

export function BrowserNavigation({
  tabs,
  profiles,
  floating,
  onFloat,
  setSelected,
  composingRef,
  setAddress,
  editingAddress,
  setEditingAddress,
  deviceToolbar,
  setDeviceToolbar,
  control,
  setProfileDialog,
  setProfileName,
  busy,
  addressInput,
  profile,
  tab,
  url,
  canNavigate,
  action,
}: TabActions &
  ProfileActions & {
    tabs?: BrowserTab[]
    profiles?: BrowserProfile[]
    onFloat: (id: string) => void
    setSelected: (id: string) => void
    composingRef: RefObject<boolean>
    setAddress: (address: string) => void
    editingAddress: boolean
    setEditingAddress: (editing: boolean) => void
    deviceToolbar: boolean
    setDeviceToolbar: (open: boolean) => void
    addressInput: RefObject<HTMLInputElement | null>
    url: string
    canNavigate: boolean
  }) {
  const tabId = tab?.id
  return (
    <>
      <div
        className={cn(
          "flex shrink-0 items-center gap-1 overflow-x-auto border-b bg-muted/20 px-1.5 py-1",
          (floating || !tab) && "hidden"
        )}
      >
        {tabs?.map((item) => (
          <div
            key={item.id}
            className={cn(
              "flex max-w-48 min-w-24 items-center rounded-md transition-colors",
              item.id === tabId ? "bg-muted" : "text-muted-foreground hover:bg-muted/60"
            )}
          >
            <Button
              variant="ghost"
              size="xs"
              className="min-w-0 flex-1 truncate text-foreground"
              aria-pressed={item.id === tabId}
              title={item.url}
              onClick={() => {
                setSelected(item.id)
                setAddress(item.url)
              }}
            >
              {item.loading ? (
                <Spinner className="size-3 shrink-0" />
              ) : (
                <Globe className="size-3 shrink-0 text-muted-foreground" />
              )}
              <span className="truncate">{item.title || "New tab"}</span>
            </Button>
            <Button
              variant="ghost"
              size="icon-xs"
              aria-label={`Close ${item.title || "new tab"}`}
              disabled={busy || !control}
              onClick={() => void action({ operation: "close", tabId: item.id })}
            >
              <X />
            </Button>
          </div>
        ))}
        <Button
          variant="ghost"
          size="icon-xs"
          aria-label="New tab"
          title="New tab"
          disabled={busy}
          onClick={() =>
            void action({ operation: "open", reuseExistingTab: false, profileId: profile })
          }
        >
          <Plus />
        </Button>
      </div>
      <form
        className={cn(
          "flex shrink-0 items-center gap-0.5 border-b px-1.5 py-1",
          floating && "hidden"
        )}
        onSubmit={(event) => {
          event.preventDefault()
          if (composingRef.current || !canNavigate) return
          try {
            const value = url.trim()
            let target = `https://duckduckgo.com/?q=${encodeURIComponent(value)}`
            if (
              /^(localhost|127\.\d+\.\d+\.\d+|\[::1\]|0\.0\.0\.0)(:\d+)?([/?#]|$)/i.test(value) ||
              /^[^/:\s]+:\d+([/?#]|$)/.test(value)
            ) {
              target = `http://${value}`
            } else if (/^https?:\/\//i.test(value)) {
              target = value
            } else if (/^[a-z][a-z\d+.-]*:/i.test(value)) {
              throw new Error("Only HTTP and HTTPS addresses are supported")
            } else if (!/\s/.test(value) && /^[^/]+\.[^/]+/.test(value)) {
              target = `https://${value}`
            }
            const address = new URL(target).href
            void action({
              operation: tabId ? "navigate" : "open",
              url: address,
              profileId: profile,
            }).then((result) => {
              if (result) {
                setAddress(address)
                setEditingAddress(false)
              }
            })
          } catch (error) {
            toast.error(error instanceof Error ? error.message : "Invalid address")
          }
        }}
      >
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label="Back"
          disabled={!tabId || !control || busy || !tab?.canGoBack}
          onClick={() => void action({ operation: "history", delta: -1 })}
        >
          <ArrowLeft />
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label="Forward"
          disabled={!tabId || !control || busy || !tab?.canGoForward}
          onClick={() => void action({ operation: "history", delta: 1 })}
        >
          <ArrowRight />
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={tab?.loading ? "Stop loading" : "Reload"}
          disabled={!tabId || !control || (busy && !tab?.loading)}
          onClick={() => void action({ operation: tab?.loading ? "stopLoading" : "reload" })}
        >
          {tab?.loading ? <X /> : <RefreshCw />}
        </Button>
        <Input
          ref={addressInput}
          aria-label="Website address"
          disabled={!!tabId && !control}
          className="mx-0.5 h-7 rounded-md border-transparent bg-muted/50 text-xs shadow-none focus-visible:bg-background"
          value={url}
          placeholder="Search or enter address"
          autoComplete="off"
          autoCapitalize="off"
          spellCheck={false}
          onFocus={(event) => {
            if (!editingAddress) setAddress(url)
            setEditingAddress(true)
            event.currentTarget.select()
          }}
          onCompositionStart={() => {
            composingRef.current = true
          }}
          onCompositionEnd={() => {
            composingRef.current = false
          }}
          onChange={(event) => {
            setEditingAddress(true)
            setAddress(event.target.value)
          }}
          onBlur={() => setEditingAddress(false)}
          onKeyDown={(event) => {
            if (event.key !== "Escape") return
            setEditingAddress(false)
            setAddress(tab?.url === "about:blank" ? "" : (tab?.url ?? ""))
            event.currentTarget.blur()
          }}
        />
        <BrowserAction
          type="button"
          label="Device toolbar"
          variant={deviceToolbar ? "secondary" : "ghost"}
          size="icon-sm"
          disabled={!tabId}
          onClick={() => setDeviceToolbar(!deviceToolbar)}
        >
          <PanelTop />
        </BrowserAction>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label="Browser profiles"
              title="Browser profiles"
            >
              <Users />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="max-h-[70vh] min-w-56 overflow-y-auto">
            <DropdownMenuGroup>
              {profiles?.map((item) => (
                <DropdownMenuItem
                  key={item.id}
                  onSelect={() =>
                    void action({ operation: "setDefaultProfile", profileId: item.id })
                  }
                >
                  {item.incognito ? (
                    <VenetianMask className="text-muted-foreground" />
                  ) : (
                    <CircleUserRound className="text-muted-foreground" />
                  )}
                  <span className="flex-1">{item.name}</span>
                  {profile === item.id ? <Check className="text-primary" /> : null}
                </DropdownMenuItem>
              ))}
            </DropdownMenuGroup>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuItem
                onSelect={() => {
                  setProfileName("")
                  setProfileDialog("create")
                }}
              >
                <Plus className="text-muted-foreground" />
                Create profile
              </DropdownMenuItem>
              <DropdownMenuItem
                disabled={profile === "default" || profile === "incognito"}
                onSelect={() => {
                  setProfileName(profiles?.find((item) => item.id === profile)?.name ?? "")
                  setProfileDialog("rename")
                }}
              >
                <Pencil className="text-muted-foreground" />
                Rename profile
              </DropdownMenuItem>
              <DropdownMenuItem
                variant="destructive"
                disabled={profile === "default" || profile === "incognito"}
                onSelect={() => void action({ operation: "deleteProfile", profileId: profile })}
              >
                <Trash2 />
                Delete profile
              </DropdownMenuItem>
            </DropdownMenuGroup>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuItem
                onSelect={() => void action({ operation: "clearCookies", profileId: profile })}
              >
                <Cookie className="text-muted-foreground" />
                Clear cookies
              </DropdownMenuItem>
              <DropdownMenuItem
                onSelect={() => void action({ operation: "clearCache", profileId: profile })}
              >
                <Eraser className="text-muted-foreground" />
                Clear cache
              </DropdownMenuItem>
              <DropdownMenuItem
                onSelect={() => void action({ operation: "clearProfile", profileId: profile })}
              >
                <RotateCcw className="text-muted-foreground" />
                Reset profile data
              </DropdownMenuItem>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label="Browser settings"
              title="Browser settings"
            >
              <MoreHorizontal />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="min-w-56">
            <DropdownMenuGroup>
              <DropdownMenuItem
                disabled={!tabId || !control || busy}
                onSelect={() => void action({ operation: "reload", ignoreCache: true })}
              >
                <RefreshCw className="text-muted-foreground" />
                Hard reload
              </DropdownMenuItem>
              <DropdownMenuItem
                disabled={!tabId}
                onSelect={() => {
                  if (tabId) onFloat(tabId)
                }}
              >
                <ExternalLink className="text-muted-foreground" />
                Float browser
              </DropdownMenuItem>
              <DropdownMenuItem
                disabled={!tabId || !control || busy}
                onSelect={() =>
                  void action({ operation: tab?.recording ? "recordingStop" : "recordingStart" })
                }
              >
                {tab?.recording ? <Square className="text-destructive" /> : <Circle />}
                {tab?.recording ? "Stop recording" : "Start recording"}
              </DropdownMenuItem>
            </DropdownMenuGroup>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuItem disabled={!tabId} onSelect={() => setDeviceToolbar(true)}>
                <Monitor className="text-muted-foreground" />
                Viewport controls
              </DropdownMenuItem>
              <DropdownMenuSub>
                <DropdownMenuSubTrigger disabled={!tabId || !control || busy}>
                  <Sun className="text-muted-foreground" />
                  Appearance
                </DropdownMenuSubTrigger>
                <DropdownMenuSubContent className="min-w-44">
                  <DropdownMenuGroup>
                    {(
                      [
                        ["system", Monitor],
                        ["light", Sun],
                        ["dark", Moon],
                      ] as const
                    ).map(([colorScheme, Icon]) => (
                      <DropdownMenuItem
                        key={colorScheme}
                        disabled={!control}
                        onSelect={() => void action({ operation: "setColorScheme", colorScheme })}
                      >
                        <Icon className="text-muted-foreground" />
                        <span className="flex-1 capitalize">{colorScheme}</span>
                        {tab?.colorScheme === colorScheme ? (
                          <Check className="text-primary" />
                        ) : null}
                      </DropdownMenuItem>
                    ))}
                  </DropdownMenuGroup>
                </DropdownMenuSubContent>
              </DropdownMenuSub>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      </form>
    </>
  )
}
export function BrowserAction({
  label,
  children,
  ...props
}: ComponentProps<typeof Button> & { label: string }) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span
          className={cn("inline-flex", props.disabled && "cursor-not-allowed")}
          tabIndex={props.disabled ? 0 : undefined}
        >
          <Button {...props} aria-label={label}>
            {children}
          </Button>
        </span>
      </TooltipTrigger>
      <TooltipContent side="top">{label}</TooltipContent>
    </Tooltip>
  )
}
