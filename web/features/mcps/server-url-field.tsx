import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group"
import { Popover, PopoverAnchor, PopoverContent } from "@/components/ui/popover"
import { Spinner } from "@/components/ui/spinner"
import { mcpFormSchema, type McpFormInput, type McpFormValues } from "@/lib/validation/mcp"
import Fuse from "fuse.js"
import { Check, ChevronDown, CircleAlert, RefreshCw, Settings2 } from "lucide-react"
import * as React from "react"
import { useController, type Control, type FieldError as RHFFieldError } from "react-hook-form"
import { findMcpServerByURL, mcpServers, renderMcpServerIcon, type McpServer } from "./catalog"

const initialServerResults = 8
const discoveryURLSchema = mcpFormSchema.shape.endpoint_url
const discoveryIcons = {
  loading: <Spinner aria-hidden="true" />,
  success: <Check />,
  error: <CircleAlert />,
  idle: <RefreshCw />,
}

const mcpServerSearch = new Fuse(mcpServers, {
  keys: ["name", "mcpUrl"],
  threshold: 0.3,
  ignoreLocation: true,
  minMatchCharLength: 2,
})

export function ServerURLField({
  control,
  authMode,
  endpointError,
  discoveryIconState,
  isRefreshingDiscovery,
  discoveryURLOverride,
  onDiscoveryURLOverrideChangeAction,
  onRefreshDiscoveryAction,
  onProviderSelectAction,
}: {
  control: Control<McpFormInput, undefined, McpFormValues>
  authMode: McpFormInput["auth_mode"]
  endpointError?: RHFFieldError
  discoveryIconState: keyof typeof discoveryIcons
  isRefreshingDiscovery: boolean
  discoveryURLOverride?: string
  onDiscoveryURLOverrideChangeAction: (value: string | undefined) => void
  onRefreshDiscoveryAction: () => void
  onProviderSelectAction?: (providerName: string) => void
}) {
  const { field } = useController({
    control,
    name: "endpoint_url",
  })
  const [serverPickerOpen, setServerPickerOpen] = React.useState(false)
  const [highlightedURL, setHighlightedURL] = React.useState<string>()
  const serverFieldRef = React.useRef<HTMLDivElement | null>(null)
  const serverInputRef = React.useRef<HTMLInputElement | null>(null)
  const serverPopoverRef = React.useRef<HTMLDivElement | null>(null)
  const typedURL = field.value.trim()
  const deferredEndpointURL = React.useDeferredValue(typedURL)
  const serverResults = React.useMemo<McpServer[]>(() => {
    const query = deferredEndpointURL
    if (!query) return mcpServers.slice(0, initialServerResults)
    const results: McpServer[] = mcpServerSearch.search(query).map((result) => result.item)
    const customURL = discoveryURLSchema.safeParse(query)
    if (customURL.success && !findMcpServerByURL(query)) {
      results.unshift({ name: "Custom Server", mcpUrl: customURL.data, icon: Settings2 })
    }
    return results
  }, [deferredEndpointURL])
  const activeURL = highlightedURL ?? (typedURL || serverResults[0]?.mcpUrl)
  const activeResultIndex = serverResults.findIndex((result) => result.mcpUrl === activeURL)

  function highlightResult(index: number) {
    const result = serverResults[index]
    if (result) setHighlightedURL(result.mcpUrl)
  }

  function isInServerField(target: EventTarget | null) {
    if (!(target instanceof Node)) return false
    return (
      serverFieldRef.current?.contains(target) === true ||
      serverPopoverRef.current?.contains(target) === true
    )
  }

  function selectServer(result: McpServer) {
    field.onChange(result.mcpUrl)
    const known = findMcpServerByURL(result.mcpUrl)
    if (known) onProviderSelectAction?.(known.name)
    setServerPickerOpen(false)
    serverInputRef.current?.focus()
  }

  return (
    <Field data-invalid={Boolean(endpointError)}>
      <FieldLabel htmlFor="mcp-endpoint-url" required>
        MCP connection endpoint
      </FieldLabel>
      <Popover open={serverPickerOpen} onOpenChange={setServerPickerOpen}>
        <PopoverAnchor asChild>
          <InputGroup ref={serverFieldRef}>
            <InputGroupAddon className="pr-0">
              {renderMcpServerIcon(typedURL, {
                className: "pointer-events-none size-4",
              })}
            </InputGroupAddon>
            <InputGroupInput
              id="mcp-endpoint-url"
              name={field.name}
              ref={(node) => {
                field.ref(node)
                serverInputRef.current = node
              }}
              value={field.value}
              onFocus={() => {
                setHighlightedURL(undefined)
                setServerPickerOpen(true)
              }}
              onBlur={(event) => {
                if (isInServerField(event.relatedTarget)) {
                  return
                }
                setServerPickerOpen(false)
                field.onBlur()
              }}
              onChange={(event) => {
                field.onChange(event)
                const nextURL = event.target.value.trim()
                if (discoveryURLOverride && discoveryURLOverride !== nextURL) {
                  onDiscoveryURLOverrideChangeAction(undefined)
                }
                const known = findMcpServerByURL(nextURL)
                if (known) onProviderSelectAction?.(known.name)
                setHighlightedURL(undefined)
                setServerPickerOpen(true)
              }}
              onKeyDown={(event) => {
                if (event.key === "Escape") {
                  event.preventDefault()
                  setServerPickerOpen(false)
                  serverInputRef.current?.focus()
                } else if (event.key === "ArrowDown") {
                  event.preventDefault()
                  setServerPickerOpen(true)
                  highlightResult(Math.min(activeResultIndex + 1, serverResults.length - 1))
                } else if (event.key === "ArrowUp") {
                  event.preventDefault()
                  highlightResult(Math.max(activeResultIndex - 1, 0))
                } else if (event.key === "Enter" && serverPickerOpen) {
                  const result = serverResults[activeResultIndex]
                  if (result) {
                    event.preventDefault()
                    selectServer(result)
                  }
                }
              }}
              placeholder="https://example.com/mcp"
              aria-invalid={Boolean(endpointError)}
              aria-required="true"
              aria-expanded={serverPickerOpen}
              aria-autocomplete="list"
              aria-controls="mcp-endpoint-url-suggestions"
              role="combobox"
              aria-describedby="mcp-endpoint-url-error"
            />
            <InputGroupAddon align="inline-end" className="gap-0 pl-0">
              {authMode === "oauth" ? (
                <InputGroupButton
                  size="icon-xs"
                  onClick={onRefreshDiscoveryAction}
                  disabled={isRefreshingDiscovery}
                  aria-label="Discover OAuth metadata"
                  aria-busy={isRefreshingDiscovery}
                >
                  {discoveryIcons[discoveryIconState]}
                </InputGroupButton>
              ) : null}
              <ChevronDown className="pointer-events-none size-4" aria-hidden="true" />
            </InputGroupAddon>
          </InputGroup>
        </PopoverAnchor>
        <PopoverContent
          ref={serverPopoverRef}
          align="start"
          className="w-(--radix-popper-anchor-width) p-0"
          onCloseAutoFocus={(event) => {
            event.preventDefault()
          }}
          onFocusOutside={(event) => {
            if (isInServerField(event.target)) {
              event.preventDefault()
            }
          }}
          onInteractOutside={(event) => {
            if (isInServerField(event.target)) {
              event.preventDefault()
            }
          }}
          onOpenAutoFocus={(event) => {
            event.preventDefault()
          }}
          sideOffset={8}
        >
          <Command shouldFilter={false} value={activeURL}>
            <CommandList id="mcp-endpoint-url-suggestions">
              <CommandEmpty>
                No known MCP servers match. You can still use the typed URL.
              </CommandEmpty>
              <CommandGroup>
                {serverResults.map((server) => (
                  <CommandItem
                    key={server.mcpUrl}
                    value={server.mcpUrl}
                    className="cursor-pointer"
                    onMouseDown={(event) => event.preventDefault()}
                    onSelect={() => selectServer(server)}
                  >
                    <span className="flex size-8 shrink-0 items-center justify-center rounded-md border bg-background">
                      <server.icon />
                    </span>
                    <span className="min-w-0 flex-1">
                      <span className="block truncate font-medium">{server.name}</span>
                      <span className="block truncate text-xs text-muted-foreground">
                        {server.mcpUrl}
                      </span>
                    </span>
                  </CommandItem>
                ))}
              </CommandGroup>
            </CommandList>
          </Command>
        </PopoverContent>
      </Popover>
      {endpointError ? <FieldError errors={[endpointError]} id="mcp-endpoint-url-error" /> : null}
    </Field>
  )
}
