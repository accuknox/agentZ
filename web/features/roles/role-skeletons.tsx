import { Card, CardHeader, CardAction, CardTitle, CardContent } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Table,
  TableHeader,
  TableHead,
  TableBody,
  TableRow,
  TableCell,
} from "@/components/ui/table"
import { AdministrationPageHeaderSkeleton } from "@/components/administration"

export function RoleEditorSkeleton({
  workspace = false,
  create = false,
}: {
  workspace?: boolean
  create?: boolean
}) {
  return (
    <div className="flex min-w-0 flex-col gap-6">
      {create ? (
        <AdministrationPageHeaderSkeleton
          title={workspace ? "Create workspace role" : "Create organization role"}
        />
      ) : null}
      <div
        aria-label="Loading permissions"
        className="flex w-full flex-col gap-6 px-4 md:px-6"
        role="status"
      >
        <div className={workspace ? "max-w-2xl" : "grid gap-5 md:grid-cols-2"}>
          {(workspace ? ["w-20"] : ["w-20", "w-28"]).map((label) => (
            <div className="flex flex-col gap-2" key={label}>
              <div className="flex h-5 items-center">
                <Skeleton className={`h-3.5 ${label}`} />
              </div>
              <Skeleton className="h-8 w-full" />
            </div>
          ))}
        </div>
        <Card className="gap-0 py-0">
          <CardHeader className="border-b bg-muted/20 py-3">
            <CardTitle>
              <div className="flex items-center gap-2">
                <Skeleton className="h-4 w-24" />
                <Skeleton className="h-5 w-6 rounded-full" />
              </div>
            </CardTitle>
            <CardAction>
              <Skeleton className="h-8 w-36" />
            </CardAction>
          </CardHeader>
          <CardContent className="flex flex-col divide-y px-0">
            {create ? (
              <div className="flex flex-col items-center gap-1 px-4 py-8">
                <div className="flex h-5 items-center">
                  <Skeleton className="h-4 w-48" />
                </div>
                <div className="flex h-5 w-full max-w-md items-center">
                  <Skeleton className="h-3.5 w-full" />
                </div>
              </div>
            ) : (
              Array.from({ length: 3 }, (_, index) => (
                <div className="flex flex-col gap-4 p-4 sm:flex-row sm:items-center" key={index}>
                  <div className="flex min-w-0 flex-1 flex-col gap-1">
                    <div className="flex h-5 items-center">
                      <Skeleton className="h-4 w-32" />
                    </div>
                    <div className="flex h-5 items-center">
                      <Skeleton className="h-3.5 w-64 max-w-full" />
                    </div>
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    <Skeleton className="h-8 w-60 max-w-[calc(100vw-6.5rem)]" />
                    <Skeleton className="size-8" />
                  </div>
                </div>
              ))
            )}
          </CardContent>
        </Card>
      </div>
      <div className="sticky bottom-0 z-20 flex flex-wrap items-center justify-end gap-2 border-t bg-background/95 px-4 py-3 backdrop-blur md:px-6">
        <Skeleton className="mr-auto h-3.5 w-32" />
        <Skeleton className="h-8 w-16" />
        <Skeleton className="h-8 w-23" />
      </div>
    </div>
  )
}

export function RoleAssignmentsSkeleton() {
  return (
    <div role="status" aria-label="Loading assignments" className="flex flex-col gap-4">
      <h2 className="px-4 text-lg font-medium md:px-6">User assignments</h2>
      <div className="w-full min-w-0 border-b">
        <Table aria-hidden>
          <TableHeader>
            <TableRow>
              <TableHead className="w-20 text-center">Assigned</TableHead>
              <TableHead>User</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {Array.from({ length: 5 }, (_, index) => (
              <TableRow key={index}>
                <TableCell className="text-center">
                  <Skeleton className="mx-auto size-4" />
                </TableCell>
                <TableCell>
                  <div className="flex items-center gap-2">
                    <Skeleton className="size-6 shrink-0 rounded-full" />
                    <div className="flex flex-col gap-1">
                      <Skeleton className="h-3.5 w-32" />
                      <Skeleton className="h-3 w-44" />
                    </div>
                  </div>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      <div className="flex justify-end px-4 pb-6 md:px-6">
        <Skeleton className="h-8 w-40" />
      </div>
    </div>
  )
}
