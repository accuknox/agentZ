import { useOAuthDiscovery } from "@/components/oauth-fields"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { browserCall, type GatewayScope } from "@/lib/gateway/call"
import { discoverMcpConnectionAuthorization } from "@/lib/gateway/client"
import { type McpFormInput, type McpFormValues } from "@/lib/validation/mcp"
import * as React from "react"
import { type UseFormReturn } from "react-hook-form"
import { oauthAdvancedFields, type OauthAdvancedFieldName } from "./mcp-authentication"

type DiscoveryForm = Pick<
  UseFormReturn<McpFormInput, undefined, McpFormValues>,
  "register" | "setValue" | "trigger"
>
export const conditionalFormFields = [
  "oauth_client_id",
  "oauth_client_secret",
  ...oauthAdvancedFields.map((field) => field.name),
  "bearer_location_header_name",
  "bearer_location_header_prefix",
] as const

export function useMcpDiscovery(
  { register, setValue, trigger }: DiscoveryForm,
  authMode: McpFormInput["auth_mode"],
  trimmedEndpointURL: string,
  oauthDiscoveryState: McpFormInput["oauth_discovery_state"],
  scope: GatewayScope
) {
  const {
    oauthQuery,
    validEndpointURL,
    isCurrentDiscoveryTarget,
    discoveryURLOverride,
    setDiscoveryURLOverride,
    discoveryWarningVisible,
    setDismissedDiscoveryWarningKey,
    currentDiscoveryState,
    discoveryIconState,
    isDiscoveryPendingForCurrentURL,
    refreshDiscovery,
  } = useOAuthDiscovery(
    "mcp",
    trimmedEndpointURL,
    authMode === "oauth",
    {
      key: [scope.organizationId, scope.workspaceId, scope.installationId],
      discover: async (endpoint_url, signal) =>
        discoverMcpConnectionAuthorization({
          ...browserCall(scope, signal),
          baseUrl: await getGatewayBaseURL(signal),
          body: { endpoint_url },
        }),
    },
    () => trigger("endpoint_url")
  )
  const oauthDiscoveryData = oauthQuery.data?.oauth
  const discoveredDefaultScopes = oauthQuery.data?.oauth.scopes
  const discoveredSupportedScopes = oauthQuery.data?.supported_scopes
  const discoveredAdditionalScopes = React.useMemo(() => {
    if (!discoveredSupportedScopes?.length) {
      return undefined
    }

    const defaultScopeSet = new Set(discoveredDefaultScopes ?? [])
    const additionalScopes = discoveredSupportedScopes.filter(
      (scope) => !defaultScopeSet.has(scope)
    )
    if (additionalScopes.length === 0) {
      return undefined
    }
    return additionalScopes
  }, [discoveredDefaultScopes, discoveredSupportedScopes])
  React.useEffect(() => {
    for (const fieldName of conditionalFormFields) {
      register(fieldName)
    }
  }, [register])

  React.useEffect(() => {
    const discoveredEndpointURL = oauthQuery.data?.endpointURL

    if (
      !oauthDiscoveryData ||
      !discoveredEndpointURL ||
      authMode !== "oauth" ||
      !isCurrentDiscoveryTarget
    ) {
      return
    }

    if (discoveredEndpointURL !== trimmedEndpointURL) {
      return
    }

    const discoveredValues = {
      oauth_issuer: oauthDiscoveryData.issuer ?? "",
      oauth_authorization_endpoint: oauthDiscoveryData.authorization_endpoint ?? "",
      oauth_token_endpoint: oauthDiscoveryData.token_endpoint ?? "",
      oauth_registration_endpoint: oauthDiscoveryData.registration_endpoint ?? "",
      oauth_resource: oauthDiscoveryData.resource ?? "",
      oauth_scopes: discoveredDefaultScopes?.join("\n") ?? "",
      oauth_location_header_name: "Authorization",
      oauth_location_header_prefix: "Bearer",
    } satisfies Record<OauthAdvancedFieldName, string>

    for (const fieldName of oauthAdvancedFields.map((field) => field.name)) {
      setValue(fieldName, discoveredValues[fieldName], {
        shouldValidate: true,
      })
    }
  }, [
    authMode,
    setValue,
    isCurrentDiscoveryTarget,
    discoveredDefaultScopes,
    oauthDiscoveryData,
    oauthQuery.data?.endpointURL,
    trimmedEndpointURL,
  ])

  React.useEffect(() => {
    if (oauthDiscoveryState === currentDiscoveryState) {
      return
    }

    setValue("oauth_discovery_state", currentDiscoveryState, {
      shouldValidate: true,
    })
  }, [currentDiscoveryState, oauthDiscoveryState, setValue])

  return {
    validEndpointURL,
    discoveryFailed: oauthQuery.isError,
    isDiscoveryPendingForCurrentURL,
    discoveredAdditionalScopes,
    warning: discoveryWarningVisible,
    dismiss: setDismissedDiscoveryWarningKey,
    endpoint: {
      discoveryIconState,
      isRefreshingDiscovery: oauthQuery.fetchStatus === "fetching",
      discoveryURLOverride,
      onDiscoveryURLOverrideChangeAction: setDiscoveryURLOverride,
      onRefreshDiscoveryAction: () => {
        void refreshDiscovery()
      },
    },
  }
}
