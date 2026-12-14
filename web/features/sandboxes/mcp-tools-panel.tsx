import { getMcpConnection, type McpConnectionSummary } from "@/lib/gateway/client"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { CircleAlert, UserCheck } from "lucide-react"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { type SelectedMcpConnectionRef, type SelectedMcpTool } from "./wizard-form"

export function McpToolsPanel({
  connection,
  selectedRef,
  onToolsChange,
  workspaceId,
}: {
  connection: McpConnectionSummary
  selectedRef?: SelectedMcpConnectionRef
  onToolsChange: (
    scope: McpConnectionSummary["scope"],
    name: string,
    tools: SelectedMcpTool[]
  ) => void
  workspaceId?: string
}) {
  const query = useQuery(
    queryOptions({
      queryKey: ["mcp-connection", workspaceId, connection.scope, connection.name],
      queryFn: async () => {
        const result = await getMcpConnection({
          baseUrl: await getGatewayBaseURL(),
          headers: workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined,
          path: { name: connection.name },
          query: { scope: connection.scope },
        })
        if (result.error) {
          throw new Error(result.error.message)
        }
        return result.data
      },
      retry: false,
      staleTime: 30_000,
    })
  )

  if (query.isPending) {
    return (
      <div className="space-y-3" role="status" aria-label="Loading tools">
        <p className="text-sm text-muted-foreground">
          Choose which tools from <em>{connection.name}</em> this Sandbox may expose to Agents.
        </p>
        <div className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,20rem),1fr))] overflow-hidden rounded border sm:mx-3">
          {[0, 1, 2].map((index) => (
            <div
              key={index}
              className="-mr-px -mb-px grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-3 border px-4 py-3"
            >
              <Skeleton className="h-5 w-32 max-w-full" />
              <div className="flex items-center gap-2">
                <Skeleton className="size-7" />
                <Skeleton className="h-[18.4px] w-8 rounded-full" />
              </div>
            </div>
          ))}
        </div>
      </div>
    )
  }

  if (query.isError) {
    return (
      <Alert variant="destructive">
        <CircleAlert aria-hidden="true" />
        <AlertDescription>{query.error.message}</AlertDescription>
      </Alert>
    )
  }

  const detail = query.data
  if (!detail.tool_catalog_ready) {
    return (
      <p className="text-sm text-muted-foreground">
        We have not finished loading the tool catalog. {detail.message}
      </p>
    )
  }
  if (detail.tools.length === 0) {
    return <p className="text-sm text-muted-foreground">This MCP connection exposes no tools.</p>
  }

  const toolsByName = new Map(selectedRef?.tools.map((tool) => [tool.name, tool]) ?? [])
  return (
    <div className="space-y-3">
      <p className="text-sm text-muted-foreground">
        Choose which tools from <em>{connection.name}</em> this Sandbox may expose to Agents.
      </p>

      <div className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,20rem),1fr))] overflow-hidden rounded border sm:mx-3">
        {detail.tools.map((tool) => {
          const selectedTool = toolsByName.get(tool.name)
          const selected = Boolean(selectedTool)
          const consentRequired = selectedTool?.requireConsent ?? false
          const consentLabel = consentRequired ? "Consent required" : "Consent not required"
          const consentActionLabel = consentRequired
            ? `Consent required for ${tool.name}. Activate to remove the requirement.`
            : `Consent not required for ${tool.name}. Activate to require consent.`

          const handleCheckedChange = (checked: boolean) => {
            if (checked) {
              onToolsChange(
                connection.scope,
                connection.name,
                [...toolsByName.values(), { name: tool.name, requireConsent: false }].toSorted(
                  (a, b) => a.name.localeCompare(b.name)
                )
              )
              return
            }

            onToolsChange(
              connection.scope,
              connection.name,
              [...toolsByName.values()].filter((value) => value.name !== tool.name)
            )
          }

          const handleConsentToggle = () => {
            if (!selectedTool) {
              return
            }

            onToolsChange(
              connection.scope,
              connection.name,
              [...toolsByName.values()]
                .map((value) =>
                  value.name === tool.name
                    ? {
                        name: value.name,
                        requireConsent: !value.requireConsent,
                      }
                    : value
                )
                .toSorted((a, b) => a.name.localeCompare(b.name))
            )
          }

          return (
            <label
              key={tool.name}
              className="-mr-px -mb-px grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-3 border px-4 py-3"
            >
              <span className="min-w-0">
                <span className="block leading-5 font-medium break-all whitespace-normal">
                  {tool.name}
                </span>
              </span>

              <div className="flex items-center justify-end gap-2">
                <Tooltip>
                  <TooltipTrigger asChild>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      disabled={!selectedTool}
                      onClick={handleConsentToggle}
                      aria-label={consentActionLabel}
                      className={
                        consentRequired
                          ? "text-primary hover:text-primary"
                          : "text-muted-foreground"
                      }
                    >
                      <UserCheck className="size-4" aria-hidden="true" />
                    </Button>
                  </TooltipTrigger>
                  <TooltipContent side="top">{consentLabel}</TooltipContent>
                </Tooltip>
                <Switch
                  checked={selected}
                  onCheckedChange={handleCheckedChange}
                  aria-label={`Enable ${tool.name}`}
                  className="shrink-0"
                />
              </div>
            </label>
          )
        })}
      </div>
    </div>
  )
}
