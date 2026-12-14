import { ErrorFrame, ErrorState } from "@/components/error-state"

export default function NotFound() {
  return (
    <ErrorFrame>
      <ErrorState
        action={{ href: "/settings/account", label: "Return to account" }}
        kind="not-found"
      />
    </ErrorFrame>
  )
}
