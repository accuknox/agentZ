"use client"

import { useEffect } from "react"
import "./globals.css"

export default function GlobalError({
  error,
  retry,
}: {
  error: Error & { digest?: string }
  retry: () => void
}) {
  useEffect(() => console.error(error), [error])
  return (
    <html lang="en">
      <head>
        <title>Application error | AgentZ</title>
      </head>
      <body className="grid min-h-svh place-items-center bg-background p-6 font-sans font-medium text-foreground antialiased">
        <main
          className="flex flex-col items-center gap-3 text-center"
          id="main-content"
          role="alert"
        >
          <h1 className="text-base font-semibold">Page could not load</h1>
          {error.digest ? (
            <p className="font-mono text-xs text-muted-foreground">Reference: {error.digest}</p>
          ) : null}
          <button
            className="h-8 rounded-lg bg-primary px-3 text-sm text-primary-foreground"
            onClick={retry}
            type="button"
          >
            Try again
          </button>
        </main>
      </body>
    </html>
  )
}
