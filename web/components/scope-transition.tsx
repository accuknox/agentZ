"use client"

import type { Route } from "next"
import Image from "next/image"
import { usePathname, useRouter } from "next/navigation"
import { createContext, useContext, useEffect, useTransition } from "react"

import { toast } from "sonner"
import { Skeleton } from "@/components/ui/skeleton"

/** Remove restoration hints after arrival so copied links retain explicit-link behavior. */
export function RestoredRoute() {
  const pathname = usePathname()
  useEffect(() => {
    const url = new URL(location.href)
    if (!url.searchParams.has("__restore") && !url.searchParams.has("__recovered")) return
    if (url.searchParams.has("__recovered"))
      toast.info("The previously viewed resource is no longer available.")
    url.searchParams.delete("__restore")
    url.searchParams.delete("__recovered")
    window.history.replaceState(null, "", `${url.pathname}${url.search}${url.hash}`)
  }, [pathname])
  return null
}

type ScopeTransition = {
  isPending: boolean
  navigate(destination: Route | Promise<Route>): void
}

const ScopeTransitionContext = createContext<ScopeTransition | null>(null)

/** AgentZSplash fills the first paint before any layout has resolved. */
export function AgentZSplash() {
  return (
    <div
      aria-label="Loading AgentZ"
      className="flex min-h-svh w-full items-center justify-center"
      role="status"
    >
      <Image
        alt="AgentZ"
        className="animate-pulse"
        height={56}
        priority
        src="/agentz-logo.svg"
        width={64}
      />
    </div>
  )
}

/** AppShellSkeleton holds the sidebar and page frame while a scope resolves. */
export function AppShellSkeleton() {
  return (
    <div aria-label="Loading page" className="flex h-svh w-full" role="status">
      <div
        aria-hidden="true"
        className="hidden w-(--sidebar-width) shrink-0 flex-col gap-3 border-r bg-sidebar p-3 group-data-[state=collapsed]/sidebar-wrapper:w-(--sidebar-width-icon) md:flex"
      >
        <Image alt="" height={24} priority src="/agentz-logo.svg" width={28} />
        {Array.from({ length: 7 }, (_, index) => (
          <Skeleton className="h-6 w-full" key={index} />
        ))}
      </div>
      <div aria-hidden="true" className="flex min-w-0 flex-1 flex-col gap-6 p-4 md:p-6">
        <Skeleton className="h-7 w-48" />
        <Skeleton className="h-4 w-80 max-w-full" />
        {Array.from({ length: 6 }, (_, index) => (
          <Skeleton className="h-10 w-full" key={index} />
        ))}
      </div>
    </div>
  )
}

export function ScopeTransitionProvider({ children }: { children: React.ReactNode }) {
  const router = useRouter()
  const [isPending, startTransition] = useTransition()

  function navigate(destination: Route | Promise<Route>) {
    startTransition(async () => {
      router.push(await destination)
    })
  }

  return (
    <ScopeTransitionContext value={{ isPending, navigate }}>
      {children}
      {isPending ? (
        <div
          aria-label="Switching scope"
          className="fixed inset-x-0 top-0 z-[100] h-0.5 animate-pulse bg-primary"
          role="status"
        />
      ) : null}
    </ScopeTransitionContext>
  )
}

export function useScopeTransition(): ScopeTransition {
  const transition = useContext(ScopeTransitionContext)
  if (!transition) {
    throw new Error("useScopeTransition must be used within ScopeTransitionProvider")
  }
  return transition
}
