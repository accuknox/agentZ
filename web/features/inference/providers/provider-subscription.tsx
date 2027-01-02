import { FeatureButton } from "@/components/cluster-features"
import { CopyButton } from "@/components/interior/copy-button"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import type { GatewayScope } from "@/lib/gateway/call"
import { type InferenceProvider, type InferenceProviderKind } from "@/lib/gateway/client"
import { Check, CircleAlert, ExternalLink, KeyRound } from "lucide-react"
import * as React from "react"
import {
  completeClaudeSubscriptionOAuthAction,
  pollInferenceProviderOAuthAction,
  startInferenceProviderOAuthAction,
  type InferenceOAuthResult,
  type SubscriptionStart,
} from "./actions"
import { FormSection } from "./provider-form"
import { ProviderIcon, providerKindLabels } from "./provider-shared"

export type SubscriptionOAuthState =
  { status: "idle" | "starting" } | SubscriptionStart | InferenceOAuthResult

export function ProviderSubscription({
  open,
  scope,
  kind,
  catalogProvider,
  provider,
  pending,
  startTransition,
  subscriptionOAuth,
  onChange,
}: {
  open: boolean
  scope: GatewayScope
  kind: InferenceProviderKind
  catalogProvider: string
  provider?: Pick<InferenceProvider, "id" | "resource_version">
  pending: boolean
  startTransition: React.TransitionStartFunction
  subscriptionOAuth: SubscriptionOAuthState
  onChange: (state: SubscriptionOAuthState) => void
}) {
  const [claudeCallback, setClaudeCallback] = React.useState("")
  const [claudeCallbackError, setClaudeCallbackError] = React.useState("")
  const connected =
    subscriptionOAuth.status === "connected" ? subscriptionOAuth.connection : undefined
  const signingIn =
    subscriptionOAuth.status === "authorization" || subscriptionOAuth.status === "challenge"
  React.useEffect(() => {
    if (!open || subscriptionOAuth.status !== "challenge") {
      return
    }

    const { id } = subscriptionOAuth
    let cancelled = false
    let timer: ReturnType<typeof setTimeout>
    const poll = (interval: number) => {
      timer = setTimeout(() => {
        void pollInferenceProviderOAuthAction(scope, id)
          .catch(() => ({ status: "pending" as const }))
          .then((result) => {
            if (cancelled) {
              return
            }
            if (result.status === "pending") {
              poll(interval)
              return
            }
            onChange(result)
          })
      }, interval * 1000)
    }
    poll(subscriptionOAuth.interval)

    return () => {
      cancelled = true
      clearTimeout(timer)
    }
  }, [onChange, open, scope, subscriptionOAuth])

  function connectSubscription() {
    setClaudeCallback("")
    setClaudeCallbackError("")
    onChange({ status: "starting" })
    startTransition(async () => {
      const result = await startInferenceProviderOAuthAction(
        scope,
        crypto.randomUUID(),
        kind,
        provider ? { id: provider.id, resourceVersion: provider.resource_version } : undefined
      )
      onChange(result)
      if (result.status !== "challenge" && result.status !== "authorization") {
        return
      }
      window.open(result.verificationUri, "_blank", "noopener,noreferrer")
    })
  }

  function completeClaudeSignIn() {
    startTransition(async () => {
      const result = await completeClaudeSubscriptionOAuthAction(scope, claudeCallback)
      if (result.status === "error") {
        setClaudeCallbackError(result.message)
        return
      }
      setClaudeCallback("")
      setClaudeCallbackError("")
      onChange(result)
    })
  }

  return (
    <FormSection icon={KeyRound} title="Subscription">
      <div className="overflow-hidden rounded-xl border bg-card">
        {connected ? (
          <div role="status" className="flex items-center gap-3 bg-success/5 p-4">
            <div className="flex size-9 shrink-0 items-center justify-center rounded-full bg-success/10 text-success-foreground">
              <Check aria-hidden className="size-4" />
            </div>
            <p className="text-sm font-medium text-success-foreground">
              Connected to {providerKindLabels[kind]}
            </p>
          </div>
        ) : (
          <>
            <div className="flex flex-wrap items-center gap-3 bg-muted/30 p-4">
              <div className="flex min-w-0 flex-1 items-center gap-3">
                <div className="flex size-10 shrink-0 items-center justify-center rounded-lg border bg-background">
                  <ProviderIcon provider={catalogProvider} kind={kind} />
                </div>
                <div>
                  <p className="text-sm font-semibold">{providerKindLabels[kind]}</p>
                  <p className="text-xs leading-relaxed text-muted-foreground">
                    {kind === "ClaudeSubscription"
                      ? "Only for external Claude Code and Claude Desktop agents."
                      : "Sign in with your ChatGPT account."}
                  </p>
                </div>
              </div>
              {!signingIn && (
                <FeatureButton
                  requires="Authorizations"
                  className="ml-auto"
                  pending={subscriptionOAuth.status === "starting"}
                  pendingLabel="Connecting..."
                  type="button"
                  onClick={connectSubscription}
                  disabled={pending || subscriptionOAuth.status === "starting"}
                >
                  {provider ? "Sign in again" : "Connect"}
                </FeatureButton>
              )}
            </div>
            {signingIn && (
              <ol className="divide-y border-t">
                {subscriptionOAuth.status === "challenge" && (
                  <SubscriptionStep number={1} title="Copy your one-time code">
                    <div className="inline-flex items-center gap-3 rounded-lg border bg-muted/40 px-3 py-1.5">
                      <code className="text-base font-semibold tracking-widest">
                        {subscriptionOAuth.userCode}
                      </code>
                      <CopyButton content={subscriptionOAuth.userCode} label="Copy sign-in code" />
                    </div>
                  </SubscriptionStep>
                )}
                <SubscriptionStep
                  number={subscriptionOAuth.status === "challenge" ? 2 : 1}
                  title={
                    subscriptionOAuth.status === "challenge"
                      ? "Enter the code in Codex"
                      : "Approve access in Claude"
                  }
                >
                  <Button type="button" size="sm" variant="outline" asChild>
                    <a href={subscriptionOAuth.verificationUri} target="_blank" rel="noreferrer">
                      {subscriptionOAuth.status === "challenge" ? "Open Codex" : "Open Claude"}
                      <ExternalLink data-icon="inline-end" />
                    </a>
                  </Button>
                </SubscriptionStep>
                {subscriptionOAuth.status === "authorization" && (
                  <SubscriptionStep number={2} title="Return to AgentZ">
                    <Field data-invalid={Boolean(claudeCallbackError)}>
                      <FieldLabel htmlFor="claude-callback">Sign-in callback URL</FieldLabel>
                      <Input
                        id="claude-callback"
                        type="password"
                        autoComplete="off"
                        spellCheck={false}
                        aria-invalid={Boolean(claudeCallbackError)}
                        aria-describedby="claude-callback-help claude-callback-error"
                        value={claudeCallback}
                        onChange={(event) => setClaudeCallback(event.target.value)}
                        placeholder="http://localhost:54545/callback?..."
                      />
                      <FieldDescription id="claude-callback-help">
                        After approving, copy the full localhost URL from your browser&apos;s
                        address bar.
                      </FieldDescription>
                      <FieldError
                        id="claude-callback-error"
                        errors={claudeCallbackError ? [{ message: claudeCallbackError }] : []}
                      />
                    </Field>
                  </SubscriptionStep>
                )}
              </ol>
            )}
            {signingIn && (
              <div className="flex flex-wrap items-center justify-end gap-2 border-t bg-muted/30 px-4 py-3">
                {subscriptionOAuth.status === "challenge" && (
                  <p
                    role="status"
                    className="mr-auto flex items-center gap-2 text-xs text-muted-foreground"
                  >
                    <Spinner aria-hidden className="size-3" /> Waiting for Codex sign-in
                  </p>
                )}
                <FeatureButton
                  requires="Authorizations"
                  type="button"
                  size="sm"
                  variant="ghost"
                  disabled={pending}
                  onClick={connectSubscription}
                >
                  Start again
                </FeatureButton>
                {subscriptionOAuth.status === "authorization" && (
                  <FeatureButton
                    requires="Authorizations"
                    type="button"
                    size="sm"
                    pending={pending}
                    pendingLabel="Completing sign-in..."
                    disabled={pending || !claudeCallback.trim()}
                    onClick={completeClaudeSignIn}
                  >
                    Complete sign-in
                  </FeatureButton>
                )}
              </div>
            )}
            {subscriptionOAuth.status === "error" ? (
              <div className="border-t p-4">
                <Alert variant="destructive">
                  <CircleAlert aria-hidden="true" />
                  <AlertTitle>Connection failed</AlertTitle>
                  <AlertDescription>{subscriptionOAuth.message}</AlertDescription>
                </Alert>
              </div>
            ) : null}
          </>
        )}
      </div>
    </FormSection>
  )
}
function SubscriptionStep({
  number,
  title,
  children,
}: {
  number: number
  title: string
  children: React.ReactNode
}) {
  return (
    <li className="flex items-start gap-3 p-4">
      <span
        aria-hidden="true"
        className="grid size-6 shrink-0 place-items-center rounded-full bg-muted text-xs font-medium"
      >
        {number}
      </span>
      <div className="min-w-0 flex-1 space-y-2">
        <p className="text-sm leading-6 font-medium">{title}</p>
        {children}
      </div>
    </li>
  )
}
