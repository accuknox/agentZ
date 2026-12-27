"use client"

import { useState } from "react"
import type { Route } from "next"
import Link from "next/link"
import { useRouter } from "@bprogress/next/app"
import { CircleAlert, Plus } from "lucide-react"
import { Controller, useForm } from "react-hook-form"
import type { z } from "zod"
import { LoadingButton } from "@/components/interior/loading-button"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { reserveClusterAction, type ReserveClusterState } from "@/features/clusters/actions"
import { lazyResolver } from "@/lib/validation/lazy-resolver"
import type { clusterFormSchema } from "@/lib/validation/organization"
import { ClusterRequirements } from "./cluster-requirements"

export function ClusterForm({ clustersHref, orgSlug }: { clustersHref: Route; orgSlug: string }) {
  const router = useRouter()
  // Each opened form keeps one ID, so a retry after a lost response returns
  // to its reservation instead of creating another.
  const [id] = useState(() => crypto.randomUUID())
  const form = useForm<z.infer<typeof clusterFormSchema>>({
    defaultValues: { id, name: "" },
    resolver: lazyResolver(
      async () => (await import("@/features/organizations/form-resolvers")).resolveCluster
    ),
  })
  const pending = form.formState.isSubmitting
  const error = form.formState.errors.root?.message
  const submit = form.handleSubmit(async (values) => {
    form.clearErrors("root")
    const result = await reserveClusterAction(orgSlug, values).catch((): ReserveClusterState => ({
      error:
        "The response was lost and the cluster may be registered. Submit again to continue its setup.",
    }))
    if (result.href) {
      router.push(result.href)
      return
    }
    const nameError = result.errors?.name?.[0]
    if (nameError) form.setError("name", { type: "server", message: nameError })
    if (result.error) form.setError("root", { type: "server", message: result.error })
  })

  return (
    <form onSubmit={submit} noValidate className="flex max-w-2xl flex-col gap-6 px-4 pb-6 md:px-6">
      {error ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertTitle>Registration incomplete</AlertTitle>
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      ) : null}
      <FieldGroup>
        <Controller
          name="name"
          control={form.control}
          render={({ field, fieldState }) => (
            <Field data-invalid={fieldState.invalid}>
              <div className="flex items-center justify-between gap-2">
                <FieldLabel htmlFor="cluster-name" required>
                  Name
                </FieldLabel>
                <ClusterRequirements />
              </div>
              <Input
                {...field}
                autoComplete="off"
                id="cluster-name"
                placeholder="e.g. Frankfurt production"
                maxLength={100}
                required
                disabled={pending}
                aria-invalid={fieldState.invalid}
                aria-describedby={fieldState.invalid ? "cluster-name-error" : undefined}
              />
              <FieldError id="cluster-name-error" errors={[fieldState.error]} />
            </Field>
          )}
        />
      </FieldGroup>
      <div className="flex flex-wrap justify-end gap-2">
        <Button asChild variant="outline">
          <Link href={clustersHref}>Cancel</Link>
        </Button>
        <LoadingButton pending={pending} pendingLabel="Registering…" type="submit">
          <Plus data-icon="inline-start" />
          Register cluster
        </LoadingButton>
      </div>
    </form>
  )
}
