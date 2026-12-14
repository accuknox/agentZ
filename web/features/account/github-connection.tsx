import type { ReactNode } from "react"
import { z } from "zod"
import type { SearchParamStringInput } from "@/lib/search-params"
import { getEnv } from "@/lib/env"
import { eq } from "drizzle-orm"
import { disconnectGitHubAction, connectGitHubAction } from "./actions"
import { githubActor } from "@/lib/coding/github"
import { getDB, schema } from "@/db"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { GitHubIcon } from "@/components/brand-icons"
import { CircleAlert } from "lucide-react"
import { GitHubConnectionButton } from "./github-connection-button"

export async function GitHubConnection({
  searchParams,
}: {
  searchParams: Promise<{ github?: SearchParamStringInput }>
}) {
  const { github: result } = z
    .object({
      github: z.enum(["failed", "disconnect_failed"]).optional().catch(undefined),
    })
    .parse(await searchParams)
  const configured = Boolean(getEnv().CODING_GITHUB_CLIENT_ID)
  const actor = await githubActor()
  const [connection] = await getDB()
    .select({ login: schema.githubConnections.login })
    .from(schema.githubConnections)
    .where(eq(schema.githubConnections.userId, actor.user.id))
  return (
    <GitHubSection>
      {result ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>
            {result === "disconnect_failed"
              ? "Could not disconnect GitHub. Try again."
              : "Could not connect to GitHub. Try again."}
          </AlertDescription>
        </Alert>
      ) : null}
      {connection ? (
        <div className="flex w-full max-w-2xl items-center gap-3 rounded-lg bg-card p-4">
          <div className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary">
            <GitHubIcon className="size-5" aria-hidden="true" />
          </div>
          <p className="min-w-0 flex-1 truncate text-sm font-medium">{connection.login}</p>
          <form action={disconnectGitHubAction}>
            <GitHubConnectionButton connected />
          </form>
        </div>
      ) : (
        <form action={connectGitHubAction}>
          <GitHubConnectionButton disabled={!configured} />
        </form>
      )}
      {!configured ? (
        <p className="text-sm text-muted-foreground">
          GitHub connections are not available yet. Contact your administrator to enable them.
        </p>
      ) : null}
    </GitHubSection>
  )
}

export function GitHubSection({ children }: { children: ReactNode }) {
  return (
    <section className="flex flex-col gap-4 px-4 md:px-6">
      <div>
        <h2 className="text-lg font-medium">GitHub</h2>
        <p className="mt-1 text-sm text-muted-foreground">
          Connect GitHub to browse repositories, push commits, and open pull requests.
        </p>
      </div>
      {children}
    </section>
  )
}
