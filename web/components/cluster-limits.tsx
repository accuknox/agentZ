import type { ReactNode } from "react"
import { CircleAlert } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import type { ClusterCapacity } from "@/lib/gateway/client"

export function ClusterLimits({
  exhausted,
  title,
  children,
}: {
  exhausted: ClusterCapacity["exhausted"]
  title: string
  children?: ReactNode
}) {
  if (!exhausted.length) return null
  return (
    <div className="px-4 md:px-6">
      <Alert variant="warning">
        <CircleAlert aria-hidden="true" />
        <AlertTitle>{title}</AlertTitle>
        <AlertDescription>
          {exhausted.map(({ code, message }) => (
            <p key={code}>{message}</p>
          ))}
          {children}
        </AlertDescription>
      </Alert>
    </div>
  )
}
