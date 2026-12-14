import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import {
  Sheet,
  SheetContent,
  SheetBody,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"

export function McpDetailsSkeleton() {
  return (
    <div role="status" aria-label="Loading MCP connection" className="space-y-6">
      <dl className="space-y-3">
        {["Name", "Endpoint"].map((label) => (
          <div key={label} className="grid gap-1 sm:grid-cols-[11rem_minmax(0,1fr)] sm:gap-3">
            <dt className="text-sm text-muted-foreground">{label}</dt>
            <dd>
              <Skeleton className="h-5 w-full" />
            </dd>
          </div>
        ))}
      </dl>
      {["Headers", "Authentication", "Discovered tools"].map((title) => (
        <section key={title} className="space-y-3">
          <h2 className="text-sm font-medium">{title}</h2>
          <Skeleton className="h-5 w-48 max-w-full" />
          {title === "Authentication" ? <Skeleton className="h-5 w-64 max-w-full" /> : null}
        </section>
      ))}
    </div>
  )
}

export function McpSheetSkeleton({
  view,
  onOpenChange,
}: {
  view?: boolean
  onOpenChange: (open: boolean) => void
}) {
  const title = view ? "MCP connection" : "Add MCP connection"
  return (
    <Sheet open onOpenChange={onOpenChange}>
      <SheetContent placeholder size={view ? "lg" : "half"}>
        <SheetHeader>
          <SheetTitle>{title}</SheetTitle>
          <SheetDescription className="sr-only">{title}</SheetDescription>
        </SheetHeader>
        {view ? (
          <SheetBody className="space-y-6">
            <McpDetailsSkeleton />
          </SheetBody>
        ) : (
          <div role="status" aria-label="Loading MCP form" className="flex min-h-0 flex-1 flex-col">
            <SheetBody className="flex flex-col gap-5">
              <FieldGroup>
                <Field>
                  <FieldLabel required>Name</FieldLabel>
                  <Skeleton className="h-8 w-full rounded-lg" />
                </Field>
                <Field>
                  <FieldLabel>Type</FieldLabel>
                  <Skeleton className="h-8 w-44 max-w-full" />
                </Field>
                <Field>
                  <FieldLabel required>MCP connection endpoint</FieldLabel>
                  <Skeleton className="h-8 w-full rounded-lg" />
                </Field>
                <div className="divide-y rounded-lg border">
                  <div className="px-4 py-[17px]">
                    <Skeleton className="h-5 w-40" />
                  </div>
                  <div className="px-4 py-[17px]">
                    <Skeleton className="h-5 w-20" />
                  </div>
                </div>
                <Field>
                  <FieldLabel>Extra headers</FieldLabel>
                  <Skeleton className="h-8 w-16" />
                </Field>
              </FieldGroup>
            </SheetBody>
            <SheetFooter>
              <Skeleton className="h-8 w-full rounded-lg" />
            </SheetFooter>
          </div>
        )}
      </SheetContent>
    </Sheet>
  )
}
