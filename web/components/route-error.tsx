"use client"

import { useEffect } from "react"
import { RefreshCw } from "lucide-react"
import { Button } from "@/components/ui/button"
import { ErrorFrame, ErrorState } from "@/components/error-state"

type RouteErrorProps = {
  error: Error & { digest?: string }
  retry: () => void
}

function RouteError({ error, retry, standalone }: RouteErrorProps & { standalone: boolean }) {
  useEffect(() => console.error(error), [error])
  return (
    <ErrorFrame standalone={standalone}>
      <ErrorState
        digest={error.digest}
        retry={
          <Button onClick={retry} type="button">
            <RefreshCw data-icon="inline-start" />
            Try again
          </Button>
        }
      />
    </ErrorFrame>
  )
}

export function PageError(props: RouteErrorProps) {
  return <RouteError {...props} standalone />
}

export function NestedPageError(props: RouteErrorProps) {
  return <RouteError {...props} standalone={false} />
}
