import type * as React from "react"
import { Timer } from "lucide-react"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { maxRunTimeoutSeconds } from "@/data/workflow-schedule.schema"

/** Edits a Workflow run's timeout in seconds, where 0 means none. */
export function TimeoutField({
  id,
  errors,
  ...props
}: Omit<React.ComponentProps<typeof Input>, "type"> & {
  id: string
  errors: ({ message?: string } | undefined)[]
}) {
  const invalid = errors.some((error) => error !== undefined)
  return (
    <Field data-invalid={invalid}>
      <FieldLabel htmlFor={id} required>
        <Timer className="size-4 text-muted-foreground" />
        Run timeout (seconds)
      </FieldLabel>
      <Input
        id={id}
        type="number"
        min={0}
        max={maxRunTimeoutSeconds}
        step={1}
        required
        aria-invalid={invalid}
        aria-describedby={`${id}-description ${id}-error`}
        {...props}
      />
      <FieldDescription id={`${id}-description`}>0 means no timeout.</FieldDescription>
      <FieldError errors={errors} id={`${id}-error`} />
    </Field>
  )
}
