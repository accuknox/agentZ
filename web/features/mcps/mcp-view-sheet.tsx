"use client"

import * as React from "react"
import { useRouter } from "next/navigation"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field"
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from "@/components/ui/accordion"
import { reauthenticateMcpAction } from "@/features/mcps/actions"
import { useOAuthPopup } from "@/lib/use-oauth-popup"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { CircleAlert, FingerprintPattern } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { browserCall } from "@/lib/gateway/call"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { McpDetailsSkeleton } from "./mcp-sheet-skeleton"
import {
  getMcpConnection,
  type McpConnectionAuthLocation,
  type ResourceScope,
} from "@/lib/gateway/client"

function locationLabel(location?: McpConnectionAuthLocation) {
  if (location?.header) {
    return location.header.prefix
      ? `${location.header.name} (${location.header.prefix})`
      : location.header.name
  }
  if (location?.query_parameter) {
    return `Query: ${location.query_parameter.name}`
  }
  if (location?.cookie) {
    return `Cookie: ${location.cookie.name}`
  }
  return "Default"
}

function DetailRow({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div className="grid gap-1 sm:grid-cols-[11rem_minmax(0,1fr)] sm:gap-3">
      <dt className="text-sm text-muted-foreground">{label}</dt>
      <dd className="break-anywhere min-w-0 text-sm">{value}</dd>
    </div>
  )
}

export function McpViewSheet({
  name,
  open,
  onOpenChangeAction,
  organizationId,
  scope,
  workspaceId,
}: {
  name: string
  open: boolean
  onOpenChangeAction: (open: boolean) => void
  organizationId: string
  scope: ResourceScope
  workspaceId?: string
}) {
  const router = useRouter()
  const [token, setToken] = React.useState("")
  const [clientId, setClientId] = React.useState("")
  const [clientSecret, setClientSecret] = React.useState("")
  const [error, setError] = React.useState("")
  const [success, setSuccess] = React.useState(false)
  const [pending, startTransition] = React.useTransition()
  const popup = useOAuthPopup("mcp-reauthenticate")
  const query = useQuery(
    queryOptions({
      enabled: open,
      queryKey: ["mcp-connection", organizationId, workspaceId, scope, name],
      queryFn: async ({ signal }) => {
        const result = await getMcpConnection({
          baseUrl: await getGatewayBaseURL(signal),
          path: { name },
          query: { scope },
          ...browserCall({ organizationId, workspaceId }, signal),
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

  let body: React.ReactNode = <McpDetailsSkeleton />
  if (query.data) {
    const connection = query.data
    const { bearer, oauth } = connection.auth
    let authentication: React.ReactNode = (
      <p className="text-sm text-muted-foreground">No authentication metadata.</p>
    )
    if (bearer) {
      authentication = (
        <dl className="space-y-3">
          <DetailRow label="Mode" value="Bearer token" />
          <DetailRow label="Token injection" value={locationLabel(bearer.location)} />
        </dl>
      )
    }
    if (oauth) {
      authentication = (
        <dl className="space-y-3">
          <DetailRow label="Mode" value="OAuth" />
          <DetailRow label="Issuer" value={oauth.issuer ?? "Not set"} />
          <DetailRow
            label="Authorization endpoint"
            value={oauth.authorization_endpoint ?? "Not set"}
          />
          <DetailRow label="Token endpoint" value={oauth.token_endpoint ?? "Not set"} />
          <DetailRow
            label="Registration endpoint"
            value={oauth.registration_endpoint ?? "Not set"}
          />
          <DetailRow label="Resource" value={oauth.resource ?? "Not set"} />
          <DetailRow
            label="Scopes"
            value={oauth.scopes?.length ? oauth.scopes.join(", ") : "Not set"}
          />
          <DetailRow label="Token injection" value={locationLabel(oauth.location)} />
        </dl>
      )
    }
    body = (
      <>
        <section className="space-y-3">
          <dl className="space-y-3">
            <DetailRow label="Name" value={connection.name} />
            <DetailRow label="Endpoint" value={connection.endpoint.url} />
          </dl>
        </section>

        <section className="space-y-3">
          <h2 className="text-sm font-medium">Headers</h2>
          {Object.entries(connection.endpoint.headers).length > 0 ? (
            <dl className="space-y-3">
              {Object.entries(connection.endpoint.headers).map(([name, value]) => (
                <DetailRow key={name} label={name} value={value} />
              ))}
            </dl>
          ) : (
            <p className="text-sm text-muted-foreground">No custom endpoint headers.</p>
          )}
        </section>

        {connection.can_reauthenticate && (bearer || oauth) ? (
          <form
            className="flex flex-col items-start gap-3"
            onSubmit={(event) => {
              event.preventDefault()
              setError("")
              setSuccess(false)
              startTransition(async () => {
                const result = await reauthenticateMcpAction(
                  { organizationId, workspaceId },
                  name,
                  connection.resource_version,
                  token,
                  clientId || undefined,
                  clientSecret || undefined
                )
                setToken("")
                setClientSecret("")
                if ("error" in result) {
                  setError(result.error.message)
                  return
                }
                if ("oauth" in result) {
                  popup.open(result.oauth, {
                    onError: setError,
                    onSuccess: () => {
                      setSuccess(true)
                      void query.refetch()
                      router.refresh()
                    },
                  })
                  return
                }
                setSuccess(true)
                await query.refetch()
                router.refresh()
              })
            }}
          >
            <h2 className="text-sm font-medium">Re-authenticate</h2>
            {bearer ? (
              <Field>
                <FieldLabel htmlFor="replacement-token">New token</FieldLabel>
                <Input
                  id="replacement-token"
                  type="password"
                  autoComplete="new-password"
                  required
                  value={token}
                  onChange={(event) => setToken(event.target.value)}
                />
              </Field>
            ) : (
              <Accordion type="single" collapsible className="rounded-lg border px-4">
                <AccordionItem value="oauth-client-credentials">
                  <AccordionTrigger className="py-4 hover:no-underline">
                    OAuth client credentials
                  </AccordionTrigger>
                  <AccordionContent>
                    <FieldGroup>
                      <FieldDescription>
                        Required when the server does not support dynamic client registration.
                      </FieldDescription>
                      <Field>
                        <FieldLabel htmlFor="replacement-client">Client ID</FieldLabel>
                        <Input
                          id="replacement-client"
                          autoComplete="off"
                          value={clientId}
                          onChange={(event) => setClientId(event.target.value)}
                        />
                      </Field>
                      <Field>
                        <FieldLabel htmlFor="replacement-secret">Client secret</FieldLabel>
                        <Input
                          id="replacement-secret"
                          type="password"
                          autoComplete="new-password"
                          value={clientSecret}
                          onChange={(event) => setClientSecret(event.target.value)}
                        />
                      </Field>
                    </FieldGroup>
                  </AccordionContent>
                </AccordionItem>
              </Accordion>
            )}
            {error ? (
              <Alert variant="destructive">
                <CircleAlert aria-hidden="true" />
                <AlertDescription>{error}</AlertDescription>
              </Alert>
            ) : null}
            {success ? (
              <p role="status" className="text-sm text-success-foreground">
                Credentials replaced.
              </p>
            ) : null}
            <Button className="self-end" type="submit" disabled={pending || Boolean(popup.flowId)}>
              <FingerprintPattern data-icon="inline-start" />
              {pending ? "Connecting…" : "Re-authenticate"}
            </Button>
          </form>
        ) : null}
        <section className="space-y-3">
          <h2 className="text-sm font-medium">Authentication</h2>
          {authentication}
        </section>

        <section className="space-y-3">
          <h2 className="text-sm font-medium">Discovered tools</h2>
          {connection.tools.length > 0 ? (
            <div className="flex flex-wrap gap-2">
              {connection.tools.map((tool) => (
                <span
                  key={tool.name}
                  className="inline-flex items-center rounded-md bg-secondary px-2 py-1 text-xs text-secondary-foreground"
                >
                  {tool.name}
                </span>
              ))}
            </div>
          ) : (
            <p className="text-sm text-muted-foreground">No tools discovered yet.</p>
          )}
        </section>
      </>
    )
  }
  if (query.error) {
    body = (
      <Alert variant="destructive">
        <CircleAlert aria-hidden="true" />
        <AlertTitle>Connection could not be loaded</AlertTitle>
        <AlertDescription>{query.error.message}</AlertDescription>
      </Alert>
    )
  }

  return (
    <Sheet open={open} onOpenChange={onOpenChangeAction}>
      <SheetContent size="lg">
        <SheetHeader>
          <SheetTitle>MCP connection</SheetTitle>
          <SheetDescription className="sr-only">View MCP connection</SheetDescription>
        </SheetHeader>
        <SheetBody className="space-y-6">{body}</SheetBody>
      </SheetContent>
    </Sheet>
  )
}
