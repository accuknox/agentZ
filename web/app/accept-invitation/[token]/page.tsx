import { Skeleton } from "@/components/ui/skeleton"
import type { Metadata } from "next"
import Link from "next/link"
import { redirect } from "next/navigation"
import { Suspense } from "react"
import { ArrowRight, CircleAlert, MailOpen, MailX } from "lucide-react"
import { StateIllustration } from "@/components/state-illustration"
import { acceptInvitationAction } from "@/features/members/actions"
import { FlowPage } from "@/features/auth/auth-page"
import { Button } from "@/components/ui/button"
import { getInvitationAcceptance } from "@/data/members"
import { signInURL } from "@/lib/sign-in-redirect"
import { Alert, AlertDescription } from "@/components/ui/alert"

export const metadata: Metadata = {
  title: "Organization Invitation",
}

type Props = PageProps<"/accept-invitation/[token]">

export default function AcceptInvitationPage(props: Props) {
  return (
    <FlowPage>
      <Suspense
        fallback={
          <div
            role="status"
            aria-label="Loading invitation"
            className="flex w-full flex-col items-center"
          >
            <StateIllustration icon={MailOpen} badge="+" className="mt-10" />
            <Skeleton className="mt-8 h-5 w-28" />
            <Skeleton className="mt-2 h-9 w-64 max-w-full" />
            <Skeleton className="mt-4 h-6 w-72 max-w-full" />
            <Skeleton className="mt-8 h-10 w-full" />
          </div>
        }
      >
        <AcceptInvitationContent {...props} />
      </Suspense>
    </FlowPage>
  )
}

async function AcceptInvitationContent({ params, searchParams }: Props) {
  const [{ token }, { error }] = await Promise.all([params, searchParams])
  const invitation = await getInvitationAcceptance(token)
  if (invitation.kind === "unauthorized") {
    redirect(signInURL({ returnTo: `/accept-invitation/${token}` }))
  }
  if (invitation.kind === "member") {
    redirect(`/orgs/${invitation.slug}`)
  }

  if (invitation.kind !== "ready") {
    const disabled = invitation.kind === "disabled"
    return (
      <>
        <StateIllustration icon={MailX} badge="!" className="mt-10" />
        <p className="mt-8 text-sm font-semibold text-muted-foreground">Organization invitation</p>
        <h1 className="mt-2 text-3xl font-semibold tracking-tight text-balance">
          {disabled ? "Your membership is disabled" : "This invitation is no longer available"}
        </h1>
        <p className="mt-4 max-w-sm leading-6 text-balance text-muted-foreground">
          {disabled
            ? "An Organization administrator must restore your membership before you can rejoin."
            : "The link has expired, was cancelled, or has already been accepted."}
        </p>
        <Button asChild className="mt-8 h-10 w-full">
          <Link href="/">Go home</Link>
        </Button>
      </>
    )
  }

  return (
    <>
      <StateIllustration icon={MailOpen} badge="+" className="mt-10" />
      <p className="mt-8 text-sm font-semibold text-primary">You&apos;re invited</p>
      <h1 className="mt-2 text-3xl font-semibold tracking-tight text-balance">
        Join {invitation.organizationName}
      </h1>
      <p className="mt-4 max-w-sm leading-6 text-balance text-muted-foreground">
        {invitation.inviterName} invited you to join {invitation.organizationName}.
      </p>
      {error ? (
        <Alert variant="destructive" className="mt-6">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>
            {error === "limit"
              ? "This Organization has reached its Member limit."
              : "This invitation could not be accepted."}
          </AlertDescription>
        </Alert>
      ) : null}
      <form action={acceptInvitationAction.bind(null, token)} className="mt-8 w-full">
        <Button className="h-10 w-full" type="submit">
          Join {invitation.organizationName}
          <ArrowRight aria-hidden="true" data-icon="inline-end" />
        </Button>
      </form>
    </>
  )
}
