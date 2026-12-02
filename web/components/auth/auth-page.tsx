import Image from "next/image"
import Link from "next/link"
import { Suspense, type ReactNode } from "react"
import { GitHubDark, GitHubLight } from "@ridemountainpig/svgl-react"
import { MailOpen, Star } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { StateIllustration } from "@/components/state-illustration"

import { AuthCarousel } from "./auth-carousel"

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
        className="relative hidden min-h-0 min-w-0 items-center justify-center overflow-hidden bg-primary/5 lg:flex"
        aria-label="Explore AgentZ"
      >
        <div className="w-full max-w-xl scale-[min(1,var(--carousel-scale))] px-6 py-6 [--carousel-scale:1.75] xl:scale-[min(1.25,var(--carousel-scale))] xl:px-8 min-[87.5rem]:scale-[min(1.5625,var(--carousel-scale))] min-[112.5rem]:scale-[min(1.75,var(--carousel-scale))] [@media(1000px<height<=1120px)]:[--carousel-scale:1.6] [@media(420px<height<=560px)]:[--carousel-scale:0.65] [@media(560px<height<=620px)]:[--carousel-scale:0.9] [@media(620px<height<=700px)]:[--carousel-scale:1] [@media(700px<height<=760px)]:[--carousel-scale:1.1] [@media(760px<height<=860px)]:[--carousel-scale:1.2] [@media(860px<height<=1000px)]:[--carousel-scale:1.35] [@media(height<=420px)]:[--carousel-scale:0.5]">
          <AuthCarousel />
        </div>
        <Button
          asChild
          variant="outline"
          size="sm"
          className="absolute right-6 bottom-6 rounded-full"
        >
          <a href="https://github.com/accuknox/agentZ/" target="_blank" rel="noopener noreferrer">
            <GitHubLight aria-hidden="true" data-icon="inline-start" className="dark:hidden" />
            <GitHubDark aria-hidden="true" data-icon="inline-start" className="hidden dark:block" />
            Star on GitHub
            <Star
              aria-hidden="true"
              data-icon="inline-end"
              className="fill-warning/15 text-warning"
            />
            <span className="sr-only"> (opens in a new tab)</span>
          </a>
        </Button>
      </aside>
    </main>
  )
}

/** AuthFormSkeleton holds an auth form's heading while its gate resolves; children reserve the rest. */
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

export function InvitationSkeleton() {
  return (
    <FlowPage>
      <StateIllustration icon={MailOpen} badge="+" className="mt-10" />
      <div
        aria-label="Loading invitation"
        className="flex w-full flex-col items-center"
        role="status"
      >
        <Skeleton className="mt-8 h-5 w-40" />
        <Skeleton className="mt-2 h-9 w-64 max-w-full" />
        <Skeleton className="mt-4 h-12 w-80 max-w-full" />
        <Skeleton className="mt-8 h-10 w-full" />
      </div>
    </FlowPage>
  )
}
