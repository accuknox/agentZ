import { Suspense } from "react"
import { FlowPage } from "@/features/auth/auth-page"
import { Skeleton } from "@/components/ui/skeleton"
import { OAuthResult } from "@/features/mcps/result"

type OAuthResultPageProps = {
  searchParams: Promise<{ status?: string; flowId?: string; message?: string; warning?: string }>
}

export const metadata = { title: "Connection result" }

export default function OAuthResultPage(props: OAuthResultPageProps) {
  return (
    <FlowPage>
      <Suspense
        fallback={
          <div
            aria-label="Loading connection result"
            className="flex w-full flex-col items-center"
            role="status"
          >
            <Skeleton className="mt-10 mb-2 h-32 w-40 rounded-3xl" />
            <Skeleton className="mt-8 h-9 w-64 max-w-full" />
            <Skeleton className="mt-4 h-6 w-56 max-w-full" />
          </div>
        }
      >
        <OAuthResultContent {...props} />
      </Suspense>
    </FlowPage>
  )
}

async function OAuthResultContent({ searchParams }: OAuthResultPageProps) {
  const { status, flowId, message, warning } = await searchParams
  return (
    <OAuthResult
      status={status === "success" ? "success" : "error"}
      flowId={flowId}
      message={message ?? ""}
      warning={warning}
    />
  )
}
