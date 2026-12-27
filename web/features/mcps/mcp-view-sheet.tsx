"use client"

import * as React from "react"
import { useRouter } from "next/navigation"
import { FeatureButton } from "@/components/cluster-features"
import { Input } from "@/components/ui/input"
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field"
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from "@/components/ui/accordion"
import {
  reauthenticateMcpAction,
  restartMcpSignInAction,
  type McpResult,
} from "@/features/mcps/actions"
import { useProviderSignIn } from "@/features/credentials/use-provider-sign-in"
import { useOAuthPopup } from "@/lib/use-oauth-popup"
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query"
import { CircleAlert, FingerprintPattern } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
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
import { Status, statuses } from "@/components/status"
import { CredentialProgress } from "@/features/credentials/credential-progress"
import { useSealedSubmission } from "@/features/credentials/use-sealed-submission"
import { McpDetailsSkeleton } from "./mcp-sheet-skeleton"
import { credentialDestination, type McpReplacement, type McpSealing } from "./sealing"
import {
  getMcpConnection,
  type McpConnectionAuthLocation,
  type McpConnectionDetail,
  type Error as GatewayError,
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

function DiscoveredTools({ connection }: { connection: McpConnectionDetail }) {
  const { message, tool_catalog_ready: ready, tools } = connection
  return (
    <section className="space-y-3">
      <h2 className="text-sm font-medium">Discovered tools</h2>
      {ready ? null : (
        <p className="text-sm text-muted-foreground">
          {tools.length > 0
            ? `These tools are from the last successful discovery and may be out of date. ${message}`
            : `Could not read this server's tools. ${message}`}
        </p>
      )}
      {ready && tools.length === 0 ? (
        <p className="text-sm text-muted-foreground">This server offers no tools.</p>
      ) : null}
      {tools.length > 0 ? (
        <div className="flex flex-wrap gap-2">
          {tools.map((tool) => (
            <span
              key={tool.name}
              className="inline-flex items-center rounded-md bg-secondary px-2 py-1 text-xs text-secondary-foreground"
            >
              {tool.name}
            </span>
          ))}
        </div>
      ) : null}
    </section>
  )
}

export function McpViewSheet({
  name,
  open,
  onOpenChangeAction,
  installationId,
  organizationId,
  scope,
  sealing,
  workspaceId,
}: {
  name: string
  open: boolean
  onOpenChangeAction: (open: boolean) => void
  installationId?: string
  organizationId: string
  scope: ResourceScope
  /** Set for the organization's own cluster. */
  sealing?: McpSealing
  workspaceId?: string
}) {
  const router = useRouter()
  const queryClient = useQueryClient()
  const [token, setToken] = React.useState("")
  // The credential in use when the person started entering the token.
  const [replaces, setReplaces] = React.useState("")
  const [savedId, setSavedId] = React.useState("")
  const [clientId, setClientId] = React.useState("")
  const [clientSecret, setClientSecret] = React.useState("")
  const [error, setError] = React.useState<Pick<GatewayError, "message" | "code">>()
  const [success, setSuccess] = React.useState(false)
  const [pending, startTransition] = React.useTransition()
  const popup = useOAuthPopup("mcp-reauthenticate")
  const target = { installationId, organizationId, workspaceId }
  const signIn = useProviderSignIn(target)
  const saveSealed = useSealedSubmission<McpReplacement>({
    prepare: (id, replacement) =>
      sealing
        ? sealing.prepareReplacementAction(id, replacement)
        : Promise.reject(new Error("Hosted connections are not encrypted in the browser")),
    submit: (id, envelope) =>
      sealing
        ? sealing.submitReplacementAction(name, id, envelope)
        : Promise.reject(new Error("Hosted connections are not encrypted in the browser")),
  })
  const connectionQuery = queryOptions({
    enabled: open,
    queryKey: ["mcp-connection", organizationId, workspaceId ?? installationId, scope, name],
    queryFn: async ({ signal }) => {
      const result = await getMcpConnection({
        baseUrl: await getGatewayBaseURL(signal),
        path: { name },
        query: { scope },
        ...browserCall({ installationId, organizationId, workspaceId }, signal),
      })
      if (result.error) {
        throw new Error(result.error.message)
      }

      return result.data
    },
    refetchInterval: ({ state: { data } }) =>
      sealing &&
      data &&
      (data.status === "Accepted" || (data.credential && data.credential.state !== "active"))
        ? 3000
        : false,
    retry: false,
    staleTime: 30_000,
  })
  const query = useQuery(connectionQuery)

  async function reauthenticate(
    connection: McpConnectionDetail,
    expectedRevision: string
  ): Promise<McpResult> {
    const { bearer, oauth } = connection.auth
    if (oauth) {
      const { location = {}, ...settings } = oauth
      return signIn({
        client:
          clientId && clientSecret
            ? { client_id: clientId, client_secret: clientSecret }
            : undefined,
        draft: JSON.stringify([connection.revision, clientId, clientSecret]),
        expected: sealing && {
          configuration: credentialDestination({ name, endpoint: connection.endpoint, location }),
          installationId: sealing.installationId,
          kind: "mcp_connection",
          oauth: settings,
          purpose: "replace",
          workspaceId,
        },
        start: (id, client) =>
          restartMcpSignInAction(target, name, connection.revision, id, client),
      })
    }
    if (!sealing || !bearer) {
      return reauthenticateMcpAction(
        { organizationId, workspaceId },
        name,
        crypto.randomUUID(),
        connection.revision,
        token
      )
    }
    const result = await saveSealed({
      credential: { token },
      expected: {
        configuration: credentialDestination({
          name,
          endpoint: connection.endpoint,
          location: bearer.location ?? {},
        }),
        installationId: sealing.installationId,
        kind: "mcp_connection",
        purpose: "replace",
        workspaceId,
      },
      settings: { expectedRevision, name },
    })
    if (result.error) return { error: result.error }
    const { credential } = result
    setSavedId(credential.id)
    // A disconnected cluster cannot be read again, but this much is known.
    queryClient.setQueryData(connectionQuery.queryKey, (data) => data && { ...data, credential })
    return { success: true }
  }

  function submit(connection: McpConnectionDetail, expectedRevision: string) {
    setError(undefined)
    setSuccess(false)
    startTransition(async () => {
      const result = await reauthenticate(connection, expectedRevision)
      if ("error" in result) {
        setError(result.error)
        if (result.error.code === "credential_changed") await query.refetch()
        return
      }
      setToken("")
      setClientSecret("")
      if ("oauth" in result) {
        popup.open(result.oauth, {
          onError: (message) => setError({ code: "oauth_failed", message }),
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
  }

  let body: React.ReactNode = <McpDetailsSkeleton />
  if (query.data) {
    const connection = query.data
    const { bearer, oauth } = connection.auth
    const { credential } = connection
    const newer = credential?.state === "active" && credential.id !== replaces ? credential : null
    let saved = success ? "Credentials replaced." : ""
    if (sealing && bearer) {
      saved = ""
      if (success && credential?.id === savedId && !credential.problem) {
        saved =
          credential.state === "active"
            ? `${sealing.clusterName} now uses the new token.`
            : `Encrypted token saved. The current one stays in use until ${sealing.clusterName} switches.`
      }
    }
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
            <DetailRow
              label="Status"
              value={
                <span className="flex flex-wrap items-center gap-2">
                  <Status {...statuses.mcp[connection.status]} />
                  <CredentialProgress credential={connection.credential} />
                  {connection.status === "Error" ? connection.message : null}
                </span>
              }
            />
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
              submit(connection, replaces)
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
                  onChange={(event) => {
                    if (!token) setReplaces(credential?.id ?? "")
                    setToken(event.target.value)
                  }}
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
                <AlertDescription>
                  <p>{error.message}</p>
                  {error.code === "credential_changed" && newer && token ? (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={pending}
                      onClick={() => {
                        setReplaces(newer.id)
                        submit(connection, newer.id)
                      }}
                    >
                      Replace the newer token
                    </Button>
                  ) : null}
                </AlertDescription>
              </Alert>
            ) : null}
            {saved ? (
              <p role="status" className="text-sm text-success-foreground">
                {saved}
              </p>
            ) : null}
            <div className="self-end">
              <FeatureButton
                requires={oauth ? "Authorizations" : []}
                type="submit"
                disabled={pending || Boolean(popup.flowId)}
              >
                <FingerprintPattern data-icon="inline-start" />
                {pending ? "Connecting…" : "Re-authenticate"}
              </FeatureButton>
            </div>
          </form>
        ) : null}
        <section className="space-y-3">
          <h2 className="text-sm font-medium">Authentication</h2>
          {authentication}
        </section>

        <DiscoveredTools connection={connection} />
      </>
    )
  }
  if (query.error && !(sealing && query.data)) {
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
        <SheetBody className="space-y-6">
          {sealing && query.data && query.error ? (
            <Alert>
              <CircleAlert aria-hidden="true" />
              <AlertTitle>Showing the last loaded details</AlertTitle>
              <AlertDescription>{query.error.message}</AlertDescription>
            </Alert>
          ) : null}
          {body}
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}
