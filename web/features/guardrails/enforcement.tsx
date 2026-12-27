"use client"

import { queryOptions, useQuery } from "@tanstack/react-query"
import { CircleAlert } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Skeleton } from "@/components/ui/skeleton"
import { Status } from "@/components/status"
import { getEffectiveGuardrails } from "@/lib/gateway/client"
import { browserCall, unwrap, type GatewayScope } from "@/lib/gateway/call"

function enforcementQuery(scope: GatewayScope, sandbox: string) {
  return queryOptions({
    queryKey: ["effective-guardrails", scope, sandbox],
    queryFn: ({ signal }) =>
      unwrap(
        getEffectiveGuardrails({
          ...browserCall(scope, signal),
          body: { assignment: {}, sandbox },
        })
      ),
    refetchInterval: ({ state }) => (state.data?.applied === false ? 5000 : false),
    retry: false,
  })
}

/** GuardrailEnforcement shows the checks a saved sandbox uses, and whether they are enforced yet. */
export function GuardrailEnforcement({ sandbox, scope }: { sandbox: string; scope: GatewayScope }) {
  const { workspaceId, organizationId, installationId } = scope
  const { data, error } = useQuery(
    enforcementQuery({ workspaceId, organizationId, installationId }, sandbox)
  )

  if (error) {
    return (
      <Alert variant="destructive">
        <CircleAlert aria-hidden="true" />
        <AlertTitle>Saved policies are not enforced</AlertTitle>
        <AlertDescription>{error.message}</AlertDescription>
      </Alert>
    )
  }
  if (!data) return <Skeleton aria-label="Loading saved policies" className="h-12" role="status" />
  if (data.checks.length === 0) {
    return <p className="text-sm text-muted-foreground">This sandbox has no saved checks.</p>
  }
  return (
    <section aria-label="Saved policies" className="flex flex-col gap-2">
      <div className="flex items-center gap-2 text-sm font-medium">
        Saved policies
        {data.applied ? (
          <Status status="succeeded" label="Enforced" />
        ) : (
          <Status
            status="pending"
            label="Not applied yet"
            message="These checks apply after an agent uses this sandbox. Model requests are refused until then."
          />
        )}
      </div>
      <ol className="divide-y text-sm">
        {data.checks.map(({ check, mandatory, policyId, policyName }) => (
          <li key={`${policyId}/${check.id}`} className="flex min-w-0 gap-4 py-2">
            <span className="min-w-0 flex-1 truncate">{check.name}</span>
            <span className="min-w-0 truncate text-muted-foreground">
              {policyName}
              {mandatory ? " · Required" : null}
            </span>
            <span className="text-muted-foreground">
              {check.mode === "audit" ? "Records only" : "Enforces"} · {check.phase}
            </span>
          </li>
        ))}
      </ol>
    </section>
  )
}
