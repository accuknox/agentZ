import { ErrorFrame, ErrorState } from "@/components/error-state"

export default function NotFound() {
  return (
    <ErrorFrame standalone>
      <ErrorState action={{ href: "/", label: "Return home" }} kind="not-found" />
    </ErrorFrame>
  )
}
