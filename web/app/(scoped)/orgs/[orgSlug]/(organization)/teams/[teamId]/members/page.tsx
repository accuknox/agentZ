import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense, type ReactNode } from "react"
import { AdministrationState } from "@/components/administration"
import { UserIdentity } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { getTeamIdentity, getTeamMembers } from "@/data/teams"

export const metadata = { title: "Members" }

type Props = PageProps<"/orgs/[orgSlug]/teams/[teamId]/members">

export default function TeamMembersPage(props: Props) {
  return (
    <Suspense
      fallback={
        <MembersTable label="Loading members">
          {Array.from({ length: 3 }, (_, index) => (
            <TableRow aria-hidden key={index}>
              <TableCell>
                <span className="flex items-center gap-2">
                  <Skeleton className="size-6 shrink-0 rounded-full" />
                  <span className="flex flex-col gap-1">
                    <Skeleton className="h-3.5 w-32" />
                    <Skeleton className="h-3 w-44" />
                  </span>
                </span>
              </TableCell>
              <TableCell>
                <Skeleton className="h-5 w-14 rounded-4xl" />
              </TableCell>
            </TableRow>
          ))}
        </MembersTable>
      }
    >
      <TeamMembers {...props} />
    </Suspense>
  )
}

function MembersTable({ children, label }: { children: ReactNode; label: string }) {
  return (
    <div className="w-full min-w-0 border-b">
      <Table aria-label={label}>
        <TableHeader>
          <TableRow>
            <TableHead>Member</TableHead>
            <TableHead className="w-24">Status</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>{children}</TableBody>
      </Table>
    </div>
  )
}

async function TeamMembers({ params }: Props) {
  const { orgSlug, teamId } = await params
  const [team, members] = await Promise.all([
    getTeamIdentity(orgSlug, teamId),
    getTeamMembers(orgSlug, teamId),
  ])
  if (team === undefined) return <AdministrationState kind="forbidden" />
  if (!team || !members) return missingRoute()

  return (
    <>
      <RememberRoute />
      {members.length ? (
        <MembersTable label={`${team.name} members`}>
          {members.map((member) => (
            <TableRow key={member.id}>
              <TableCell>
                <UserIdentity email={member.email} image={member.image} name={member.name} />
              </TableCell>
              <TableCell>
                <Badge variant="success">Active</Badge>
              </TableCell>
            </TableRow>
          ))}
        </MembersTable>
      ) : (
        <AdministrationState kind="empty" title="No members" />
      )}
    </>
  )
}
