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
type McpCatalogResult =
  | {
      kind: "catalog"
      server: McpServer
    }
  | {
      kind: "custom"
      mcpUrl: string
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
}: {
  control: Control<McpFormInput, undefined, McpFormValues>
  authMode: McpFormInput["auth_mode"]
  endpointError?: RHFFieldError
  discoveryIconState: "idle" | "loading" | "error" | "success"
  isRefreshingDiscovery: boolean
  discoveryURLOverride?: string
  onDiscoveryURLOverrideChangeAction: (value: string | undefined) => void
  onRefreshDiscoveryAction: () => void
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
  const typedURL = (field.value ?? "").trim()
  const deferredEndpointURL = React.useDeferredValue(typedURL)
  const serverResults = React.useMemo(() => {
    const query = deferredEndpointURL
    const catalogResults = query
      ? mcpServerSearch.search(query).map((result) => result.item)
      : mcpServers.slice(0, initialServerResults)
    const results: McpCatalogResult[] = catalogResults.map((server) => ({
      kind: "catalog",
      server,
    }))
    const hasExactCatalogURL = findMcpServerByURL(query) !== undefined

    if (!query) {
      return results
    }

    const customURL = discoveryURLSchema.safeParse(query)
    if (customURL.success && !hasExactCatalogURL) {
      results.unshift({
        kind: "custom",
        mcpUrl: customURL.data,
      })
    }

    return results
  }, [deferredEndpointURL])
  const activeURL = highlightedURL ?? (typedURL || resultURL(serverResults[0]))
  const activeResultIndex = serverResults.findIndex((result) => resultURL(result) === activeURL)

  function highlightResult(index: number) {
    const result = serverResults[index]
    if (result) {
      setHighlightedURL(resultURL(result))
    }
  }

  function isInServerField(target: EventTarget | null) {
    if (!(target instanceof Node)) {
      return false
    }

    return (
      serverFieldRef.current?.contains(target) === true ||
      serverPopoverRef.current?.contains(target) === true
    )
  }

  function selectServer(result: McpCatalogResult) {
    field.onChange(resultURL(result))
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
              {renderMcpServerIcon((field.value ?? "").trim(), {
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
              value={field.value ?? ""}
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
                if (discoveryURLOverride && discoveryURLOverride !== event.target.value.trim()) {
                  onDiscoveryURLOverrideChangeAction(undefined)
                }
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
                  {discoveryIconState === "loading" ? (
                    <Spinner aria-hidden="true" />
                  ) : discoveryIconState === "success" ? (
                    <Check />
                  ) : discoveryIconState === "error" ? (
                    <CircleAlert />
                  ) : (
                    <RefreshCw />
                  )}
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
                {serverResults.map((result) => {
                  if (result.kind === "catalog") {
                    const Icon = result.server.icon
                    return (
                      <CommandItem
                        key={result.server.mcpUrl}
                        value={result.server.mcpUrl}
                        className="cursor-pointer"
                        onMouseDown={(event) => {
                          event.preventDefault()
                        }}
                        onSelect={() => {
                          selectServer(result)
                        }}
                      >
                        <span className="flex size-8 shrink-0 items-center justify-center rounded-md border bg-background">
                          <Icon />
                        </span>
                        <span className="min-w-0 flex-1">
                          <span className="block truncate font-medium">{result.server.name}</span>
                          <span className="block truncate text-xs text-muted-foreground">
                            {result.server.mcpUrl}
                          </span>
                        </span>
                      </CommandItem>
                    )
                  }

                  return (
                    <CommandItem
                      key={result.mcpUrl}
                      value={result.mcpUrl}
                      className="cursor-pointer"
                      onMouseDown={(event) => {
                        event.preventDefault()
                      }}
                      onSelect={() => {
                        selectServer(result)
                      }}
                    >
                      <span className="flex size-8 shrink-0 items-center justify-center rounded-md border bg-background">
                        <Settings2 />
                      </span>
                      <span className="min-w-0 flex-1">
                        <span className="block truncate font-medium">Custom Server</span>
                        <span className="block truncate text-xs text-muted-foreground">
                          {result.mcpUrl}
                        </span>
                      </span>
                    </CommandItem>
                  )
                })}
              </CommandGroup>
            </CommandList>
          </Command>
        </PopoverContent>
      </Popover>
      {endpointError ? <FieldError errors={[endpointError]} id="mcp-endpoint-url-error" /> : null}
    </Field>
  )
}

function resultURL(result: McpCatalogResult | undefined) {
  if (!result) {
    return undefined
  }
  return result.kind === "catalog" ? result.server.mcpUrl : result.mcpUrl
}
