import { useId, useLayoutEffect, useRef, useState } from "react"
import { LoadingButton } from "@/components/interior/loading-button"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import type { BrowserRequest, BrowserTab } from "@/lib/gateway/client"

type BrowserLoginProps = {
  login: NonNullable<BrowserTab["login"]>
  busy: boolean
  action: (request: BrowserRequest) => Promise<unknown>
  onInspect: () => void
}

/** Every step of a sign-in shares one form, so the next step replaces fields in place. */
export function BrowserLogin({ login, busy, action, onInspect }: BrowserLoginProps) {
  const id = useId()
  const form = useRef<HTMLFormElement>(null)
  const username = useRef<HTMLInputElement>(null)
  const password = useRef<HTMLInputElement>(null)
  const code = useRef<HTMLInputElement>(null)
  const continued = useRef(false)
  const [submitting, setSubmitting] = useState(false)
  const { attemptId, kind } = login
  const manual = kind === "manual"

  useLayoutEffect(() => {
    form.current?.scrollIntoView({ block: "nearest" })
    if (password.current) password.current.value = ""
    if (code.current) code.current.value = ""
    // Opening by itself must not take the person's place in chat. Their answer moves them on.
    const next = username.current?.value ? password.current : (username.current ?? code.current)
    if (continued.current) next?.focus({ preventScroll: true })
    continued.current = false
  }, [attemptId])

  return (
    <form
      ref={form}
      aria-label="Sign in"
      aria-busy={submitting}
      autoComplete="off"
      className="relative flex min-w-0 flex-col gap-3 bg-background px-3.5 py-2.5 text-sm motion-safe:animate-in motion-safe:duration-150 motion-safe:fade-in"
      onSubmit={(event) => {
        event.preventDefault()
        if (busy || manual) return
        continued.current = true
        setSubmitting(true)
        void action({
          operation: "submitLogin",
          attemptId,
          username: username.current?.value,
          password: password.current?.value,
          code: code.current?.value,
        }).finally(() => setSubmitting(false))
      }}
    >
      <div className="my-auto space-y-3">
        {kind === "password" && (
          <>
            <div className="space-y-1">
              <label htmlFor={`${id}-username`}>Email or username</label>
              <Input
                id={`${id}-username`}
                ref={username}
                placeholder="Enter your email or username"
                required
                readOnly={busy}
                maxLength={1024}
                autoCapitalize="none"
                spellCheck={false}
              />
            </div>
            <div className="space-y-1">
              <label htmlFor={`${id}-password`}>Password</label>
              <Input
                id={`${id}-password`}
                ref={password}
                placeholder="Enter your password"
                type="password"
                required
                readOnly={busy}
                maxLength={4096}
              />
            </div>
          </>
        )}
        {kind === "code" && (
          <div className="space-y-1">
            <label htmlFor={`${id}-code`}>Verification code</label>
            <Input
              id={`${id}-code`}
              ref={code}
              placeholder="Enter the code"
              type="password"
              required
              readOnly={busy}
              maxLength={128}
              autoComplete="one-time-code"
            />
          </div>
        )}
        {manual && <p>Finish on the site, then release control.</p>}
        <p className="text-xs leading-relaxed text-muted-foreground">
          Anyone who uses this agent can use the signed-in account.
        </p>
      </div>
      <div className="flex items-center justify-end gap-1">
        <Button
          type="button"
          size="sm"
          variant="ghost"
          className="mr-auto -ml-2.5"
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
          <LoadingButton
            type="submit"
            size="sm"
            className="disabled:opacity-100"
            pending={submitting}
            pendingLabel={kind === "code" ? "Verifying" : "Signing in"}
          >
            {kind === "code" ? "Verify" : "Sign in"}
          </LoadingButton>
        )}
      </div>
    </form>
  )
}
