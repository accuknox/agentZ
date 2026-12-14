import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import { InputsSkeleton, TimeoutSkeleton } from "../form-skeleton"

export function ScheduleSheetSkeleton({
  editing = false,
  onOpenChange,
}: {
  editing?: boolean
  onOpenChange: (open: boolean) => void
}) {
  return (
    <Sheet open onOpenChange={onOpenChange}>
      <SheetContent placeholder size="half">
        <SheetHeader>
          <SheetTitle>{editing ? "Edit schedule" : "New schedule"}</SheetTitle>
          <SheetDescription asChild>
            <div role="status" aria-label="Loading schedule">
              <Skeleton className="h-5 w-72 max-w-full" />
            </div>
          </SheetDescription>
        </SheetHeader>
        <div aria-hidden className="flex min-h-0 flex-1 flex-col">
          <SheetBody className="flex flex-col gap-4">
            <FieldGroup>
              {["Name", "Workflow name", "Schedule", "Time zone"].map((label) => (
                <Field key={label}>
                  <FieldLabel required>{label}</FieldLabel>
                  <Skeleton className="h-8 w-full rounded-lg" />
                  {label !== "Time zone" ? <Skeleton className="h-5 w-64 max-w-full" /> : null}
                </Field>
              ))}
              <TimeoutSkeleton />
              {["Successful run history limit", "Failed run history limit"].map((label) => (
                <Field key={label}>
                  <div className="flex items-center justify-between gap-2">
                    <FieldLabel required>{label}</FieldLabel>
                    <Skeleton className="h-4 w-6" />
                  </div>
                  <div className="flex h-9 items-center pb-2">
                    <Skeleton className="h-2.5 w-full" />
                  </div>
                  <Skeleton className="h-5 w-48 max-w-full" />
                </Field>
              ))}
              <InputsSkeleton />
            </FieldGroup>
          </SheetBody>
          <SheetFooter>
            <Skeleton className="h-8 w-full rounded-lg" />
          </SheetFooter>
        </div>
      </SheetContent>
    </Sheet>
  )
}
