import { Brain, Cable, KeyRound, Layers3, Tag } from "lucide-react"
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
import { FormSection } from "./providers/provider-form"

function InputSkeleton({ label, required = true }: { label: string; required?: boolean }) {
  return (
    <Field>
      <FieldLabel required={required}>{label}</FieldLabel>
      <Skeleton className="h-8 w-full rounded-lg" />
    </Field>
  )
}

export function InferenceSheetSkeleton({
  memberCount = 1,
  pool,
  editing,
  onOpenChange,
}: {
  memberCount?: number
  pool?: boolean
  editing?: boolean
  onOpenChange: (open: boolean) => void
}) {
  const title = pool
    ? editing
      ? "Edit Pool"
      : "New Pool"
    : editing
      ? "Edit inference provider"
      : "Add inference provider"
  return (
    <Sheet open onOpenChange={onOpenChange}>
      <SheetContent size="half">
        <SheetHeader>
          <SheetTitle className="flex items-center gap-2">
            {pool ? (
              <Layers3 className="size-4" />
            ) : editing ? (
              <Skeleton className="size-4" />
            ) : null}
            {title}
          </SheetTitle>
          <SheetDescription className={pool ? undefined : "sr-only"}>
            {pool ? "Choose a primary model, then set the order of its backups." : title}
          </SheetDescription>
          {editing && !pool ? (
            <div className="pt-1">
              <Skeleton className="h-6 w-40" />
            </div>
          ) : null}
        </SheetHeader>
        <div role="status" aria-label="Loading form" className="flex min-h-0 flex-1 flex-col">
          {pool ? (
            <SheetBody className="space-y-7">
              <FieldGroup>
                <InputSkeleton label="Name" />
                <Field orientation="horizontal">
                  <div className="flex-1">
                    <FieldLabel>Automatic failover</FieldLabel>
                    <Skeleton className="h-10 w-full" />
                  </div>
                  <Skeleton className="h-5 w-8 rounded-full" />
                </Field>
              </FieldGroup>
              <section className="space-y-3">
                <div className="flex items-start justify-between gap-4">
                  <div className="flex-1">
                    <h2 className="text-sm font-medium">Members</h2>
                    <Skeleton className="h-5 w-full" />
                  </div>
                  <Skeleton className="h-7 w-28" />
                </div>
                <div className="space-y-2">
                  {Array.from({ length: memberCount }, (_, index) => (
                    <div
                      key={index}
                      className="grid grid-cols-[auto_minmax(0,1fr)_auto] gap-2 rounded-lg border bg-background p-3 shadow-xs"
                    >
                      <Skeleton className="mt-6 size-7" />
                      <div className="grid min-w-0 gap-3 sm:grid-cols-2">
                        <InputSkeleton required={false} label={`Provider ${index + 1}`} />
                        <InputSkeleton required={false} label="Model" />
                      </div>
                      <Skeleton className="mt-6 size-7" />
                    </div>
                  ))}
                </div>
              </section>
              <section className="space-y-3">
                <div>
                  <h2 className="text-sm font-medium">Pool Contract</h2>
                  <Skeleton className="h-5 w-full" />
                </div>
                {editing ? (
                  <div className="grid gap-4 rounded-lg border bg-muted/30 p-4 sm:grid-cols-2">
                    {Array.from({ length: 4 }, (_, i) => (
                      <div key={i} className="space-y-1">
                        <Skeleton className="h-4 w-24" />
                        <Skeleton className="h-5 w-full" />
                      </div>
                    ))}
                  </div>
                ) : (
                  <div className="rounded-lg border-2 border-dashed border-muted-foreground/50 p-4">
                    <Skeleton className="h-5 w-full" />
                  </div>
                )}
              </section>
            </SheetBody>
          ) : (
            <SheetBody>
              <FieldGroup>
                <FormSection icon={Tag} title="Identity">
                  <InputSkeleton label="Display name" />
                  <InputSkeleton label="Provider" />
                  {editing ? <Skeleton className="h-5 w-72 max-w-full" /> : null}
                </FormSection>
                <FormSection icon={Cable} title="Connection">
                  <Skeleton className="h-12 w-full rounded-lg border" />
                </FormSection>
                <FormSection
                  icon={KeyRound}
                  title="Credentials"
                  description={editing ? "Leave blank to keep the current credentials." : undefined}
                >
                  <Field>
                    <Skeleton className="h-5 w-20" />
                    <Skeleton className="h-8 w-full" />
                  </Field>
                </FormSection>
                <FormSection icon={Brain} title="Models">
                  <InputSkeleton label="Models" />
                </FormSection>
              </FieldGroup>
            </SheetBody>
          )}
          <SheetFooter>
            <Skeleton className="h-8 w-full rounded-lg" />
          </SheetFooter>
        </div>
      </SheetContent>
    </Sheet>
  )
}
