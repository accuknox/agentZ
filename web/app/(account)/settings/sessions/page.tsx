import { RequestError } from "@/components/request-error"
import type { Metadata } from "next"
import { Suspense } from "react"
import { AdministrationPageHeader } from "@/components/administration"
import { and, asc, desc, eq, gt } from "drizzle-orm"
import * as z from "zod"
import { getAuthSession } from "@/lib/auth"
import { getDB, schema } from "@/db"
import { SessionsTable } from "@/features/sessions/sessions-table"
import { searchParamStringSchema } from "@/lib/search-params"

export const metadata: Metadata = {
  title: "Sessions",
}

const searchSchema = z.object({
  sort_by: searchParamStringSchema.pipe(z.enum(["created_at", "updated_at"]).default("updated_at")),
  sort_order: searchParamStringSchema.pipe(z.enum(["asc", "desc"]).default("desc")),
})

export default function SessionsPage({ searchParams }: PageProps<"/settings/sessions">) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader title="Sessions" />
      <Suspense fallback={<SessionsTable sorting={searchSchema.parse({})} />}>
        <Sessions searchParams={searchParams} />
      </Suspense>
    </div>
  )
}

async function Sessions({ searchParams }: Pick<PageProps<"/settings/sessions">, "searchParams">) {
  const parsed = searchSchema.safeParse(await searchParams)
  if (!parsed.success)
    return (
      <RequestError
        resetFilters
        title="Invalid session sorting"
        description="Choose a supported sort field and order."
      />
    )
  const auth = await getAuthSession()
  if (!auth) return null
  const { session, user } = auth.session
  const column =
    parsed.data.sort_by === "created_at" ? schema.sessions.createdAt : schema.sessions.updatedAt
  const rows = await getDB()
    .select({
      createdAt: schema.sessions.createdAt,
      token: schema.sessions.token,
      updatedAt: schema.sessions.updatedAt,
      userAgent: schema.sessions.userAgent,
    })
    .from(schema.sessions)
    .where(and(eq(schema.sessions.userId, user.id), gt(schema.sessions.expiresAt, new Date())))
    .orderBy(
      desc(eq(schema.sessions.token, session.token)),
      parsed.data.sort_order === "asc" ? asc(column) : desc(column),
      asc(schema.sessions.id)
    )

  return <SessionsTable sessions={{ currentToken: session.token, rows }} sorting={parsed.data} />
}
