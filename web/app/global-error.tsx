"use client"

import { PageError } from "@/components/error-state"
import "./globals.css"

export default function GlobalError({
  error,
  retry,
}: {
  error: Error & { digest?: string }
  retry: () => void
}) {
  return (
    <html lang="en">
      <head>
        <title>Application error | AgentZ</title>
      </head>
      <body className="bg-background font-sans font-medium text-foreground antialiased">
        <PageError error={error} retry={retry} />
      </body>
    </html>
  )
}
