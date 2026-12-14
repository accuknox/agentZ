"use client"

import type { GuardrailConnection } from "@/lib/gateway/client"
import { useRouter } from "next/navigation"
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
import { Badge } from "@/components/ui/badge"

export function GuardrailSheetSkeleton({
  connection,
  policy,
  editing,
  readOnly,
  mandatory,
  basePath,
  onClose,
}: {
  connection?: GuardrailConnection
  policy?: boolean
  editing?: boolean
  readOnly?: boolean
  mandatory?: boolean
  basePath?: `/orgs/${string}/guardrails`
  onClose?: () => void
}) {
  const provider = connection?.provider ?? "Bedrock"
  const router = useRouter()
  const title = readOnly ? "Guardrail" : editing ? "Edit guardrail" : "Add guardrail"
  const name = (
    <Field>
      <FieldLabel required={policy || !readOnly}>Name</FieldLabel>
      <Skeleton className="h-8 w-full rounded-lg" />
    </Field>
  )
  return (
    <Sheet
      open
      onOpenChange={(open) => {
        if (!open) {
          if (onClose) onClose()
          else if (basePath) router.push(`${basePath}/policies`)
        }
      }}
    >
      <SheetContent placeholder size="half">
        <SheetHeader>
          <SheetTitle className="flex items-center gap-2">
            <Skeleton className="size-4" />
            {title} {policy ? "policy" : "provider"}
          </SheetTitle>
          <SheetDescription className="sr-only">Loading form</SheetDescription>
          {readOnly || mandatory ? (
            <div className={policy ? "flex flex-wrap items-center gap-2 pt-1" : "flex"}>
              {readOnly ? <Badge variant="secondary">Read only</Badge> : null}
              {mandatory ? <Badge variant="secondary">Required by the organization</Badge> : null}
            </div>
          ) : null}
        </SheetHeader>
        <div className="flex min-h-0 flex-1 flex-col" role="status" aria-label="Loading form">
          {policy ? (
            <SheetBody className="flex flex-col gap-5">
              {name}
              <section>
                <div className="mb-1 flex items-center justify-between gap-2">
                  <h2 className="text-sm font-medium">Checks</h2>
                  {!readOnly ? <Skeleton className="h-7 w-28" /> : null}
                </div>
                <div className="rounded-lg border-2 border-dashed border-muted-foreground/50 p-4">
                  <Skeleton className="mx-auto h-5 w-20" />
                </div>
              </section>
              <Skeleton className="h-10.5 w-full" />
            </SheetBody>
          ) : (
            <SheetBody>
              <FieldGroup>
                {name}
                <Field>
                  <FieldLabel required={!readOnly}>Service</FieldLabel>
                  <Skeleton className="h-8 w-full" />
                  {!editing ? <Skeleton className="h-5 w-full" /> : null}
                </Field>
                {provider === "Bedrock" || provider === "Webhook" ? (
                  <Field>
                    <FieldLabel required={!readOnly}>
                      {provider === "Bedrock" ? "AWS region" : "Endpoint"}
                    </FieldLabel>
                    <Skeleton className="h-8 w-full" />
                    {!readOnly ? <Skeleton className="h-5 w-full" /> : null}
                  </Field>
                ) : null}
                <div className="flex flex-col gap-4">
                  {readOnly || connection?.credentialsConfigured ? (
                    <Skeleton className="h-4 w-56 max-w-full" />
                  ) : null}
                  {!readOnly
                    ? (provider === "Bedrock" ? [0, 1, 2] : [0]).map((index) => (
                        <Field key={index}>
                          <Skeleton className="h-5 w-28" />
                          <Skeleton
                            className={provider === "ModelArmor" ? "h-40 w-full" : "h-8 w-full"}
                          />
                          {index === 2 || provider === "ModelArmor" ? (
                            <Skeleton className="h-5 w-full" />
                          ) : null}
                        </Field>
                      ))
                    : null}
                </div>
                {provider === "Webhook" && !readOnly ? <Skeleton className="h-5 w-full" /> : null}
                <Skeleton className="h-10.5 w-full" />
              </FieldGroup>
            </SheetBody>
          )}
          {!readOnly ? (
            <SheetFooter>
              <Skeleton className="h-8 w-full rounded-lg" />
            </SheetFooter>
          ) : null}
        </div>
      </SheetContent>
    </Sheet>
  )
}
