import { Timer } from "lucide-react"
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Skeleton } from "@/components/ui/skeleton"

export function TimeoutSkeleton() {
  return (
    <Field>
      <FieldLabel required>
        <Timer className="size-4 text-muted-foreground" />
        Run timeout (seconds)
      </FieldLabel>
      <Skeleton className="h-8 w-full rounded-lg" />
      <FieldDescription>0 means no timeout.</FieldDescription>
    </Field>
  )
}

export function InputsSkeleton() {
  return (
    <Field>
      <FieldLabel>Inputs</FieldLabel>
      <FieldGroup>
        {[0, 1, 2].map((index) => (
          <Field key={index}>
            <div className="flex flex-col gap-2">
              <Skeleton className="h-5 w-28" />
              <Skeleton className="h-8 w-full rounded-lg" />
            </div>
          </Field>
        ))}
      </FieldGroup>
    </Field>
  )
}
