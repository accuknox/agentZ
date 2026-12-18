import { Skeleton } from "@/components/ui/skeleton"
import {
  Table,
  TableHeader,
  TableHead,
  TableBody,
  TableRow,
  TableCell,
} from "@/components/ui/table"
import { EffectiveAccessFrame } from "@/components/administration"

export function EffectiveAccessSkeleton() {
  return (
    <EffectiveAccessFrame
      canvas={
        <div
          className="flex h-full min-h-[34rem] min-w-0 flex-col"
          role="status"
          aria-label="Loading effective access"
        >
          <div className="flex items-center gap-3 border-b bg-background/95 p-3">
            <Skeleton className="h-8 w-40" />
          </div>
          <Skeleton className="min-h-0 flex-1 rounded-none bg-sidebar" />
        </div>
      }
      table={
        <div className="w-full min-w-0 border-b">
          <Table aria-hidden>
            <TableHeader>
              <TableRow>
                <TableHead className="w-36">Source</TableHead>
                <TableHead className="hidden w-48 @2xl:table-cell">Scope</TableHead>
                <TableHead className="hidden @2xl:table-cell">Path</TableHead>
                <TableHead className="w-64">Effective grant</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {Array.from({ length: 3 }, (_, index) => (
                <TableRow key={index}>
                  <TableCell className="w-36">
                    <Skeleton className="h-4 w-24" />
                    <Skeleton className="mt-1 h-3 w-28 @2xl:hidden" />
                    <Skeleton className="mt-1 h-3 w-36 @2xl:hidden" />
                  </TableCell>
                  <TableCell className="hidden w-48 @2xl:table-cell">
                    <Skeleton className="h-4 w-24" />
                  </TableCell>
                  <TableCell className="hidden @2xl:table-cell">
                    <Skeleton className="h-4 w-36" />
                  </TableCell>
                  <TableCell className="w-64">
                    <Skeleton className="h-4 w-28" />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      }
    />
  )
}
