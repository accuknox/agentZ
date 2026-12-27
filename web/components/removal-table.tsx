import Link from "next/link"
import type { Route } from "next"
import { Status, statuses } from "@/components/status"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"

const phases: Record<string, string> = {
  requested: "Waiting for cleanup to start.",
  work: "Stopping active work and settling results.",
  agents: "Removing agents, sessions and home storage.",
  resources: "Removing workspace resources and verifying credentials.",
  namespace: "Verifying removal on the cluster.",
}

type Removal = {
  id: string
  name: string
  outcome: "pending" | "unverified" | "deleted"
  problem?: string
  phase?: string
}

export function RemovalTable({
  title,
  rows,
  orgSlug,
}: {
  title: string
  rows: Removal[]
  orgSlug?: string
}) {
  if (!rows.length) return null
  const progress = rows.some((row) => row.outcome !== "deleted")
  return (
    <div className="@container border-y" aria-live="polite">
      <Table pageGutters aria-label={title} className="w-full table-fixed">
        <TableHeader>
          <TableRow>
            <TableHead className="@xl:w-1/3">{title}</TableHead>
            <TableHead className="w-32">Status</TableHead>
            {progress ? <TableHead className="hidden @xl:table-cell">Progress</TableHead> : null}
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map(({ id, name, outcome, problem, phase }) => {
            let status = <Status {...statuses.workspace.deleting} />
            let detail: string | undefined = problem || phases[phase ?? "requested"]
            if (problem) status = <Status status="unacked" label="Waiting" />
            if (outcome === "unverified") {
              status = <Status status="failed" label="Not verified" />
              detail = "The cluster was abandoned, so data or work may remain there."
            }
            if (outcome === "deleted") {
              status = <Status {...statuses.cluster.deleted} />
              detail = undefined
            }
            return (
              <TableRow key={id}>
                <TableCell className="py-3 wrap-anywhere whitespace-normal">
                  {orgSlug ? (
                    <Link
                      className="font-medium underline underline-offset-4"
                      href={`/orgs/${orgSlug}/clusters/${id}` as Route}
                    >
                      {name}
                    </Link>
                  ) : (
                    <span className="font-medium">{name}</span>
                  )}
                  {detail ? (
                    <p className="mt-1 text-xs text-muted-foreground @xl:hidden">{detail}</p>
                  ) : null}
                </TableCell>
                <TableCell>{status}</TableCell>
                {progress ? (
                  <TableCell className="hidden wrap-anywhere whitespace-normal text-muted-foreground @xl:table-cell">
                    {detail}
                  </TableCell>
                ) : null}
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </div>
  )
}
