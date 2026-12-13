import Image from "next/image"
import Link from "next/link"
import { Suspense, type ReactNode } from "react"
import { GitHubIcon } from "@/components/brand-icons"
import { Star } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"

import { AuthCarousel } from "./auth-carousel"
import { authSlides } from "./auth-slides"

export function AuthPage({ children, fallback }: { children: ReactNode; fallback: ReactNode }) {
  return (
    <main
      id="main-content"
      className="grid min-h-svh w-full lg:h-svh lg:min-h-0 lg:grid-cols-[2fr_3fr] lg:overflow-hidden"
    >
      <div className="flex min-h-0 flex-col gap-8 px-6 py-6 sm:px-10 lg:overflow-y-auto lg:px-12">
        <Link
          href="/"
          prefetch={false}
          aria-label="AgentZ home"
          className="flex w-fit items-center gap-2.5"
        >
          <Image
            src="/agentz-logo.svg"
            alt=""
            width={500}
            height={438}
            className="h-auto w-[35px]"
          />
          <span className="text-2xl font-semibold tracking-tight">AgentZ</span>
        </Link>
        <div className="flex flex-1 items-center justify-center pb-6">
          <div className="w-full max-w-[360px]">
            <Suspense fallback={fallback}>{children}</Suspense>
          </div>
        </div>
      </div>
      <aside
        className="relative hidden min-h-0 min-w-0 flex-col items-center overflow-y-auto bg-primary/5 lg:flex"
        aria-label="Explore AgentZ"
      >
        <div className="my-auto w-full max-w-3xl shrink-0 px-8 py-4">
          <AuthCarousel slides={authSlides} />
        </div>
        <Button
          asChild
          variant="outline"
          size="sm"
          className="mr-6 mb-6 shrink-0 self-end rounded-full"
        >
          <a href="https://github.com/accuknox/agentZ/" target="_blank" rel="noopener noreferrer">
            <GitHubIcon aria-hidden="true" data-icon="inline-start" />
            Star on GitHub
            <Star
              aria-hidden="true"
              data-icon="inline-end"
              className="fill-warning/15 text-warning-foreground"
            />
            <span className="sr-only"> (opens in a new tab)</span>
          </a>
        </Button>
      </aside>
    </main>
  )
}

/** AuthFormSkeleton holds an auth form's heading while its gate resolves. Children reserve the rest. */
export function AuthFormSkeleton({ children, label }: { children: ReactNode; label: string }) {
  return (
    <div aria-label={label} className="flex flex-col gap-7" role="status">
      <div className="flex flex-col gap-2">
        <Skeleton className="h-9 w-3/4" />
        <Skeleton className="h-5" />
      </div>
      {children}
    </div>
  )
}

export function AuthFieldSkeleton({ described = false }: { described?: boolean }) {
  return (
    <div className="flex flex-col gap-2">
      <Skeleton className="h-4.75 w-24" />
      <Skeleton className="h-8" />
      {described ? <Skeleton className="h-10.5" /> : null}
    </div>
  )
}

/** FlowPage frames a standalone flow step outside the app shell: invitations, results and setup. */
export function FlowPage({ children }: { children: ReactNode }) {
  return (
    <main
      className="flex min-h-svh w-full items-center justify-center px-6 py-12"
      id="main-content"
    >
      <section className="flex w-full max-w-md flex-col items-center text-center">
        <div className="flex items-center gap-2.5">
          <Image src="/agentz-logo.svg" alt="" width={32} height={28} className="h-7 w-8" />
          <span className="text-lg font-semibold tracking-tight">AgentZ</span>
        </div>
        {children}
      </section>
    </main>
  )
}
