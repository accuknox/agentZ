"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import { Controller, useForm, useWatch } from "react-hook-form"
import { zodResolver } from "@hookform/resolvers/zod"
import type { z } from "zod"
import type { Route } from "next"
import Link from "next/link"
import { useRouter } from "@bprogress/next/app"
import { startTransition, useActionState, useState } from "react"
import {
  Box,
  CircleAlert,
  Code2,
  Layers,
  Plus,
  Wrench,
  BrickWallShield,
  Plug,
  Sparkles,
} from "lucide-react"
import { GuardrailProviderIcon } from "@/features/guardrails/provider-shared"
import { ProviderIcon } from "@/features/inference/providers/provider-shared"
import { renderMcpServerIcon } from "@/features/mcps/catalog"
import {
  clusterInheritanceAction,
  createWorkspaceAction,
  type CreateWorkspaceFormState,
} from "@/features/workspaces/actions"
import { queryOptions, skipToken, useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectTrigger,
  SelectValue,
  SelectContent,
  SelectGroup,
  SelectItem,
} from "@/components/ui/select"
import {
  MultiSelectDropdown,
  type MultiSelectDropdownOption,
} from "@/components/ui/multi-select-dropdown"
import type { SelectedOrganizationResources, WorkspaceMemberCandidate } from "@/lib/gateway/client"
import { zCreateWorkspaceRequest } from "@/lib/gateway/client/zod.gen"
import type { getWorkspaceCreation } from "@/data/workspaces"
import { workspaceNameSchema } from "@/lib/validation/organization"
import { toast } from "sonner"

type WorkspaceCreationResources = NonNullable<
  Awaited<ReturnType<typeof getWorkspaceCreation>>["resources"]
>

type WorkspaceFormProps = {
  candidates: WorkspaceMemberCandidate[]
  placements: NonNullable<Awaited<ReturnType<typeof getWorkspaceCreation>>["placements"]>
  orgSlug: string
  resources: WorkspaceCreationResources
}

export function WorkspaceForm(props: WorkspaceFormProps) {
  const { candidates, orgSlug, resources, placements } = props

  const router = useRouter()
  const [confirmationOpen, setConfirmationOpen] = useState(false)
  const form = useForm<z.infer<typeof zCreateWorkspaceRequest>>({
    resolver: zodResolver(
      zCreateWorkspaceRequest.extend({
        name: workspaceNameSchema.pipe(zCreateWorkspaceRequest.shape.name),
      })
    ),
    defaultValues: {
      name: "",
      type: "general",
      admin_member_ids: [],
      selected_organization_resources: {
        guardrail_connections: [],
        guardrail_policies: [],
        skills: [],
        sandboxes: [],
        mcp_connections: [],
        inference_providers: [],
      },
    },
  })
  const [name, workspaceType, admins, inherited, installationId] = useWatch({
    control: form.control,
    name: [
      "name",
      "type",
      "admin_member_ids",
      "selected_organization_resources",
      "installation_id",
    ],
  })
  const [state, formAction, pending] = useActionState<CreateWorkspaceFormState, FormData>(
    async (state, formData) => {
      const result = await createWorkspaceAction(orgSlug, state, formData)
      if (result.href) {
        toast.success("Workspace created")
        router.push(result.href)
      }
      return result
    },
    {}
  )

  const placement = placements.find((target) => target.id === installationId)
  const inheritance = useQuery(
    queryOptions({
      queryKey: ["cluster-inheritance", orgSlug, installationId],
      queryFn:
        installationId === undefined
          ? skipToken
          : async () => {
              const result = await clusterInheritanceAction(orgSlug, installationId)
              if (!result?.options)
                throw new Error(result?.error ?? "This cluster could not be read.")
              return result.options
            },
      retry: false,
    })
  )
  const adminOptions = candidates.map((candidate) => ({
    image: candidate.image,
    initials: (candidate.name || candidate.email).slice(0, 1).toUpperCase(),
    label: candidate.name ? `${candidate.name} (${candidate.email})` : candidate.email,
    value: candidate.member_id,
  }))
  const hostedOptions = {
    guardrail_connections: resources.guardrail_connections.map((item) => ({
      iconElement: <GuardrailProviderIcon provider={item.provider} />,
      label: item.displayName,
      value: item.name,
    })),
    guardrail_policies: resources.guardrail_policies.map((item) => ({
      icon: BrickWallShield,
      label: item.displayName,
      value: item.name,
    })),
    skills: resources.skills.map((name) => ({ icon: Wrench, label: name, value: name })),
    sandboxes: resources.sandboxes.map((name) => ({ icon: Box, label: name, value: name })),
    mcp_connections: resources.mcp_connections.map(({ endpoint_url, name }) => ({
      iconElement: renderMcpServerIcon(endpoint_url, {
        "aria-hidden": true,
        className: "size-4 shrink-0",
      }),
      label: name,
      value: name,
    })),
    inference_providers: resources.inference_providers.map(
      ({ catalog_provider, display_name, id, kind }) => ({
        iconElement: (
          <ProviderIcon className="size-4 shrink-0" provider={catalog_provider} kind={kind} />
        ),
        label: `${display_name} (${id})`,
        value: id,
      })
    ),
  } satisfies Record<keyof SelectedOrganizationResources, MultiSelectDropdownOption[]>
  // A Hosted resource can share a name with one on the cluster, so never mix them.
  const resourceOptions:
    Record<keyof SelectedOrganizationResources, MultiSelectDropdownOption[]> | undefined =
    installationId ? clusterOptions(inheritance.data) : hostedOptions
  const errors = state.errors

  return (
    <>
      <form
        noValidate
        onSubmit={form.handleSubmit((values) => {
          if (!confirmationOpen) {
            setConfirmationOpen(true)
            return
          }
          const formData = new FormData()
          formData.set("name", values.name)
          if (values.installation_id) formData.set("installation_id", values.installation_id)
          formData.set("type", values.type ?? "general")
          for (const id of values.admin_member_ids) formData.append("admin_member_ids", id)
          for (const { field, key } of inheritanceCategories)
            for (const name of values.selected_organization_resources[key] ?? [])
              formData.append(field, name)
          startTransition(() => formAction(formData))
        })}
        className="flex max-w-2xl flex-col gap-6 px-4 pb-6 md:px-6"
        id="workspace-form"
      >
        <FieldGroup>
          <Controller
            name="type"
            control={form.control}
            render={({ field }) => (
              <Field>
                <FieldLabel htmlFor="workspace-type">Workspace type</FieldLabel>
                <Select
                  name={field.name}
                  value={field.value}
                  onValueChange={(value) => {
                    if (value === "coding") form.setValue("installation_id", undefined)
                    field.onChange(value)
                  }}
                  disabled={pending}
                >
                  <SelectTrigger
                    ref={field.ref}
                    onBlur={field.onBlur}
                    id="workspace-type"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      <SelectItem value="general">
                        <Layers aria-hidden="true" />
                        General purpose
                      </SelectItem>
                      <SelectItem value="coding">
                        <Code2 aria-hidden="true" />
                        Coding
                        <Badge variant="secondary">Preview</Badge>
                      </SelectItem>
                    </SelectGroup>
                  </SelectContent>
                </Select>
              </Field>
            )}
          />
          {workspaceType === "general" && placements.length > 0 && (
            <Field>
              <FieldLabel htmlFor="workspace-placement">Placement</FieldLabel>
              <Select
                value={installationId ?? "hosted"}
                disabled={pending}
                onValueChange={(value) => {
                  form.setValue("installation_id", value === "hosted" ? undefined : value)
                  for (const { key } of inheritanceCategories)
                    form.setValue(`selected_organization_resources.${key}`, [])
                }}
              >
                <SelectTrigger
                  className="w-full"
                  id="workspace-placement"
                  aria-describedby="placement-help"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    <SelectItem value="hosted">Hosted</SelectItem>
                    {placements.map((target) => (
                      <SelectItem key={target.id} value={target.id} disabled={!target.selectable}>
                        Cluster · {target.name}
                        {!target.selectable && target.message && (
                          <span className="text-xs"> · {target.message}</span>
                        )}
                      </SelectItem>
                    ))}
                  </SelectGroup>
                </SelectContent>
              </Select>
              <FieldDescription id="placement-help">Placement is permanent.</FieldDescription>
              {placement?.message && (
                <Alert>
                  <CircleAlert aria-hidden="true" />
                  <AlertDescription>{placement.message}</AlertDescription>
                </Alert>
              )}
            </Field>
          )}

          <Controller
            name="name"
            control={form.control}
            render={({ field, fieldState }) => (
              <Field data-invalid={fieldState.invalid || Boolean(errors?.name)}>
                <FieldLabel htmlFor="workspace-name" required>
                  Name
                </FieldLabel>
                <Input
                  {...field}
                  id="workspace-name"
                  required
                  autoComplete="off"
                  maxLength={80}
                  disabled={pending}
                  placeholder="e.g. Research lab"
                  aria-invalid={fieldState.invalid || Boolean(errors?.name)}
                  aria-describedby="workspace-name-error"
                />
                <FieldError id="workspace-name-error" errors={[fieldState.error]}>
                  {errors?.name?.[0]}
                </FieldError>
              </Field>
            )}
          />
          <Controller
            name="admin_member_ids"
            control={form.control}
            render={({ field, fieldState }) => (
              <Field data-invalid={fieldState.invalid || Boolean(errors?.admin_member_ids)}>
                <FieldLabel htmlFor="workspace-admins">Initial administrators</FieldLabel>
                <MultiSelectDropdown
                  ref={field.ref}
                  onBlurAction={field.onBlur}
                  id="workspace-admins"
                  disabled={pending}
                  invalid={fieldState.invalid || Boolean(errors?.admin_member_ids)}
                  onValueChangeAction={field.onChange}
                  options={adminOptions}
                  placeholder="No initial administrators"
                  searchPlaceholder="Search active members…"
                  value={field.value}
                  aria-describedby="workspace-admins-error"
                />
                <FieldError id="workspace-admins-error" errors={[fieldState.error]}>
                  {errors?.admin_member_ids?.[0]}
                </FieldError>
              </Field>
            )}
          />

          {inheritance.error ? (
            <Alert>
              <CircleAlert aria-hidden="true" />
              <AlertTitle>Inherited resources are unavailable</AlertTitle>
              <AlertDescription>
                {inheritance.error.message} You can create the workspace now and choose them later.
              </AlertDescription>
            </Alert>
          ) : (
            <div className="grid gap-4 pt-2">
              <h3 className="font-medium">Inherited organization resources</h3>
              {inheritanceCategories.map(({ key, label }) => (
                <Controller
                  key={key}
                  name={`selected_organization_resources.${key}`}
                  control={form.control}
                  render={({ field, fieldState }) => (
                    <Field data-invalid={fieldState.invalid}>
                      <FieldLabel htmlFor={`inherited-${key}`}>{label}</FieldLabel>
                      <MultiSelectDropdown
                        ref={field.ref}
                        onBlurAction={field.onBlur}
                        id={`inherited-${key}`}
                        disabled={pending || !resourceOptions}
                        onValueChangeAction={field.onChange}
                        options={resourceOptions?.[key] ?? []}
                        placeholder={
                          resourceOptions ? `No ${label.toLowerCase()} selected` : "Loading…"
                        }
                        searchPlaceholder={`Search ${label.toLowerCase()}...`}
                        value={field.value}
                        invalid={fieldState.invalid}
                        aria-describedby={fieldState.invalid ? `inherited-${key}-error` : undefined}
                      />
                      <FieldError id={`inherited-${key}-error`} errors={[fieldState.error]} />
                    </Field>
                  )}
                />
              ))}
            </div>
          )}
        </FieldGroup>

        <div className="flex flex-wrap justify-end gap-2">
          <Button asChild variant="outline">
            <Link href={`/orgs/${orgSlug}/workspaces` as Route}>Cancel</Link>
          </Button>
          <Button disabled={pending} type="submit">
            Create workspace
          </Button>
        </div>
      </form>

      <Dialog onOpenChange={setConfirmationOpen} open={confirmationOpen}>
        <DialogContent className="sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>Confirm workspace creation</DialogTitle>
            <DialogDescription>
              Confirm the initial administrators and inherited resources before creating the
              Workspace.
            </DialogDescription>
          </DialogHeader>
          <div className="max-h-[min(60dvh,36rem)] overflow-y-auto py-2">
            <dl className="grid gap-4">
              <div className="grid gap-1 sm:grid-cols-[10rem_1fr]">
                <dt className="text-muted-foreground">Name</dt>
                <dd className="font-medium">{name}</dd>
              </div>
              <div className="grid gap-1 sm:grid-cols-[10rem_1fr]">
                <dt className="text-muted-foreground">Workspace type</dt>
                <dd>{workspaceType === "coding" ? "Coding" : "General purpose"}</dd>
              </div>
              <div className="grid gap-1 sm:grid-cols-[10rem_1fr]">
                <dt className="text-muted-foreground">Placement</dt>
                <dd>
                  {installationId ? `Cluster · ${placement?.name ?? installationId}` : "Hosted"}
                </dd>
              </div>
              <div className="grid gap-1 sm:grid-cols-[10rem_1fr]">
                <dt className="text-muted-foreground">Administrators</dt>
                <dd>
                  {admins.length === 0
                    ? "None"
                    : candidates
                        .filter((candidate) => admins.includes(candidate.member_id))
                        .map((candidate) => candidate.name || candidate.email)
                        .join(", ")}
                </dd>
              </div>
              <div className="grid gap-1 sm:grid-cols-[10rem_1fr]">
                <dt className="text-muted-foreground">Inherited resources</dt>
                <dd>
                  {Object.values(inherited).reduce((count, names) => count + names.length, 0)}{" "}
                  selected
                </dd>
              </div>
            </dl>
          </div>
          {state.error ? (
            <Alert variant="destructive">
              <CircleAlert aria-hidden="true" />
              <AlertTitle>Workspace could not be created</AlertTitle>
              <AlertDescription>{state.error}</AlertDescription>
            </Alert>
          ) : null}
          <DialogFooter>
            <DialogClose asChild>
              <Button disabled={pending} type="button" variant="outline">
                Cancel
              </Button>
            </DialogClose>
            <LoadingButton
              pending={pending}
              pendingLabel="Creating…"
              data-dialog-submit
              form="workspace-form"
              type="submit"
            >
              <Plus data-icon="inline-start" />
              Confirm and create
            </LoadingButton>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

type ClusterInheritance = NonNullable<
  NonNullable<Awaited<ReturnType<typeof clusterInheritanceAction>>>["options"]
>

function clusterOptions(options: ClusterInheritance | undefined) {
  if (!options) return
  const withIcon = (key: keyof ClusterInheritance, icon: typeof Box) =>
    options[key].map((option) => ({ ...option, icon }))
  return {
    guardrail_connections: withIcon("guardrail_connections", BrickWallShield),
    guardrail_policies: withIcon("guardrail_policies", BrickWallShield),
    skills: withIcon("skills", Wrench),
    sandboxes: withIcon("sandboxes", Box),
    mcp_connections: withIcon("mcp_connections", Plug),
    inference_providers: withIcon("inference_providers", Sparkles),
  }
}

const inheritanceCategories = [
  {
    field: "inherited_guardrail_connections",
    key: "guardrail_connections",
    label: "Guardrail providers",
  },
  {
    field: "inherited_guardrail_policies",
    key: "guardrail_policies",
    label: "Guardrail Policies",
  },
  { field: "inherited_skills", key: "skills", label: "Skills" },
  { field: "inherited_sandboxes", key: "sandboxes", label: "Sandboxes" },
  {
    field: "inherited_mcp_connections",
    key: "mcp_connections",
    label: "MCP connections",
  },
  {
    field: "inherited_inference_providers",
    key: "inference_providers",
    label: "Inference providers",
  },
] as const
