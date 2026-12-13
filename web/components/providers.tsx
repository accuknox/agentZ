"use client"

import "@/lib/gateway/client-interceptors"
import { getQueryClient } from "@/lib/utils"
import { QueryClientProvider } from "@tanstack/react-query"
import { ProgressProvider } from "@bprogress/next/app"
import { ThemeProvider } from "next-themes"
import {
  Fragment,
  Suspense,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react"
import { authClient } from "@/lib/auth-client"
import { clearGatewayTokens } from "@/lib/gateway/browser-runtime"
import { TooltipProvider } from "@/components/ui/tooltip"
import { SidebarProvider, useSidebar } from "@/components/ui/sidebar"
import { Toaster } from "@/components/ui/sonner"
import { ScopeTransitionProvider } from "@/components/scope-transition"
import { usePathname, useRouter } from "next/navigation"

const sidebarStyle: CSSProperties & { "--sidebar-width": string } = {
  "--sidebar-width": "20rem",
}

type Session = typeof authClient.$Infer.Session

export default function Providers({
  children,
  requestStateSync,
}: {
  children: ReactNode
  requestStateSync?: ReactNode
}) {
  const queryClient = getQueryClient()
  const router = useRouter()
  const [identityGeneration, setIdentityGeneration] = useState(0)
  const onUserChange = useCallback(() => {
    // Better Auth broadcasts identity changes to other tabs too. Userless
    // query keys and delayed disk writes must not survive that boundary.
    void queryClient.cancelQueries().then(() => {
      queryClient.clear()
      void import("@/features/chat/cache").then(({ chatCache }) => chatCache.clear())
      setIdentityGeneration((generation) => generation + 1)
      router.refresh()
    })
  }, [queryClient, router])
  return (
    <QueryClientProvider client={queryClient}>
      <ProgressProvider
        height="2px"
        color="var(--primary)"
        options={{ showSpinner: false }}
        shallowRouting
        delay={100}
      >
        <ThemeProvider
          attribute="class"
          defaultTheme="system"
          enableSystem
          disableTransitionOnChange
        >
          <ScopeTransitionProvider>
            <TooltipProvider delayDuration={450}>
              <SidebarProvider style={sidebarStyle}>
                <Fragment key={identityGeneration}>{children}</Fragment>
                {requestStateSync}
                <Suspense fallback={null}>
                  <SessionObserver onUserChange={onUserChange} />
                </Suspense>
              </SidebarProvider>
            </TooltipProvider>
          </ScopeTransitionProvider>
          <Toaster position="top-right" />
        </ThemeProvider>
      </ProgressProvider>
    </QueryClientProvider>
  )
}

function SessionObserver({ onUserChange }: { onUserChange: () => void }) {
  const organizationPath = usePathname().split("/").slice(0, 3).join("/")
  const { data: session, isPending } = authClient.useSession()
  const previousUser = useRef<string | null | undefined>(undefined)
  const userID = session?.user.id ?? null
  useEffect(() => {
    clearGatewayTokens()
  }, [userID, session?.session.id, organizationPath])
  useEffect(() => {
    if (isPending) return
    const previous = previousUser.current
    previousUser.current = userID
    if (previous !== undefined && previous !== userID) onUserChange()
  }, [isPending, onUserChange, userID])
  return null
}

export function RequestStateHydrator({
  session,
  sidebarDefaultOpen,
  hideSidebarScrollbar,
}: {
  session: Session | null
  sidebarDefaultOpen: boolean
  hideSidebarScrollbar: boolean
}) {
  const { syncSidebarState } = useSidebar()
  useState(() => authClient.hydrateSession(session))
  const hydrated = useRef(session)
  useEffect(() => {
    if (hydrated.current === session) return
    hydrated.current = session
    authClient.hydrateSession(session)
  }, [session])
  useLayoutEffect(() => {
    syncSidebarState({ open: sidebarDefaultOpen, hideScrollbar: hideSidebarScrollbar })
  }, [hideSidebarScrollbar, sidebarDefaultOpen, syncSidebarState])
  return null
}
