import { LockKeyhole } from "lucide-react"
import { useId, useRef } from "react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import type { BrowserRequest, BrowserTab } from "@/lib/gateway/client"

type BrowserLoginProps = {
  login: NonNullable<BrowserTab["login"]>
  busy: boolean
  action: (request: BrowserRequest) => Promise<unknown>
  onInspect: () => void
}

export function BrowserLogin({ login, busy, action, onInspect }: BrowserLoginProps) {
  const secretId = useId()
  const username = useRef<HTMLInputElement>(null)
  const password = useRef<HTMLInputElement>(null)
  const code = useRef<HTMLInputElement>(null)
  const { attemptId, kind, origin } = login
  const manual = kind === "manual"

  return (
    <form
      key={attemptId}
      aria-label="Private sign-in"
      autoComplete="off"
      className="w-full min-w-0 space-y-3 rounded-2xl border bg-background p-4 text-sm"
      onSubmit={(event) => {
        event.preventDefault()
        if (busy || manual) return
        const request: BrowserRequest = {
          operation: "submitLogin",
          attemptId,
          username: username.current?.value,
          password: password.current?.value,
          code: code.current?.value,
        }
        event.currentTarget.reset()
        void action(request)
      }}
    >
      <header className="flex items-center gap-3">
        <LockKeyhole className="size-4 shrink-0 text-muted-foreground" />
        <div className="min-w-0 flex-1">
          <p className="font-medium">
            {kind === "code" ? "Verify your account" : "Sign in to continue"}
          </p>
          <p dir="ltr" className="text-xs break-all text-muted-foreground">
            {origin}
          </p>
        </div>
        <span className="rounded-full bg-muted px-2 py-1 text-xs font-medium">Private</span>
      </header>
      {kind === "password" && (
        <>
          <label className="block space-y-1">
            <span>Email or username</span>
            <Input
              ref={username}
              required
              disabled={busy}
              maxLength={1024}
              autoCapitalize="none"
              spellCheck={false}
            />
          </label>
          <div className="space-y-1">
            <label htmlFor={secretId}>Password</label>
            <Input
              id={secretId}
              ref={password}
              type="password"
              required
              disabled={busy}
              maxLength={4096}
            />
          </div>
        </>
      )}
      {kind === "code" && (
        <div className="space-y-1">
          <label htmlFor={secretId}>Verification code</label>
          <Input
            id={secretId}
            ref={code}
            type="password"
            required
            disabled={busy}
            maxLength={128}
            autoComplete="one-time-code"
          />
        </div>
      )}
      {manual && <p>Complete verification on the site, then return control to the agent.</p>}
      <p className="text-xs leading-relaxed text-muted-foreground">
        The agent is paused. Check what’s visible before you return control. Anyone who uses this
        agent can use the signed-in account.
      </p>
      <div className="flex flex-wrap items-center justify-end gap-1">
        <Button
          type="button"
          size="sm"
          variant="ghost"
          className="mr-auto"
          disabled={busy}
          onClick={() => void action({ operation: "cancelLogin", attemptId })}
        >
          Skip
        </Button>
        <Button
          type="button"
          size="sm"
          variant={manual ? "default" : "ghost"}
          onClick={onInspect}
          disabled={busy}
        >
          View site
        </Button>
        {!manual && (
          <Button type="submit" size="sm" disabled={busy}>
            {kind === "code" ? "Verify" : "Sign in"}
          </Button>
        )}
      </div>
    </form>
  )
}
