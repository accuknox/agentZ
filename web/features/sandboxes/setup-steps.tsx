import { type SandboxEnvironment } from "@/lib/gateway/client"
import { zodResolver } from "@hookform/resolvers/zod"
import { CircleAlert } from "lucide-react"
import { Controller, useForm, useWatch } from "react-hook-form"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Status, statuses } from "@/components/status"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { PackageSearch } from "./package-search"
import {
  type SandboxWizardMode,
  nameHints,
  identitySchema,
  packageStepSchema,
  type SandboxIdentity,
  type PackageStepValues,
  formIdByStep,
  StepNavigation,
} from "./wizard-form"

type PackageStepProps = {
  environment?: SandboxEnvironment
  installedPackages: string[]
  selectedPackages: string[]
  onNext: (packages: string[]) => void
}

export function IdentityForm({
  defaultValues,
  mode,
  onNext,
}: {
  defaultValues: SandboxIdentity
  mode: SandboxWizardMode
  onNext: (data: SandboxIdentity) => void
}) {
  const form = useForm<SandboxIdentity>({
    resolver: zodResolver(identitySchema),
    defaultValues,
  })
  const lockName = mode === "update"

  return (
    <form
      id="sandbox-form-identity"
      onSubmit={form.handleSubmit(onNext)}
      className="flex min-h-full w-full min-w-0 flex-col gap-5"
      noValidate
    >
      <FieldGroup>
        <Controller
          name="name"
          control={form.control}
          render={({ field, fieldState }) => (
            <Field data-invalid={fieldState.invalid} data-disabled={lockName}>
              <FieldLabel htmlFor="sandbox-form-name" required>
                Name
              </FieldLabel>
              <Input
                id="sandbox-form-name"
                {...field}
                disabled={lockName}
                readOnly={lockName}
                autoFocus
                autoComplete="off"
                placeholder="my-sandbox"
                aria-invalid={fieldState.invalid}
                aria-required="true"
                aria-describedby="sandbox-form-name-error"
              />
              <FieldDescription>{nameHints[mode]}</FieldDescription>
              {fieldState.invalid && (
                <FieldError errors={[fieldState.error]} id="sandbox-form-name-error" />
              )}
            </Field>
          )}
        />
      </FieldGroup>
      <StepNavigation pending={form.formState.isSubmitting} />
    </form>
  )
}

export function PackageStep({
  environment,
  installedPackages,
  selectedPackages,
  onNext,
}: PackageStepProps) {
  const form = useForm<PackageStepValues>({
    resolver: zodResolver(packageStepSchema),
    defaultValues: {
      packages: selectedPackages,
    },
  })
  const selected = useWatch({
    control: form.control,
    name: "packages",
    defaultValue: selectedPackages,
  })

  return (
    <form
      id={formIdByStep.packages}
      onSubmit={form.handleSubmit((data) => onNext(data.packages))}
      className="flex min-h-full w-full min-w-0 flex-col gap-5"
      noValidate
    >
      {environment?.state === "failed" && (
        <Alert variant="destructive">
          <CircleAlert aria-hidden />
          <AlertTitle>Environment build failed</AlertTitle>
          <AlertDescription className="font-mono whitespace-pre-wrap">
            {environment.message}
          </AlertDescription>
        </Alert>
      )}
      {environment && environment.state !== "failed" && (
        <div className="flex items-center gap-2 text-sm text-muted-foreground">
          Environment
          <Status
            {...statuses.sandboxEnvironment[environment.state]}
            message={environment.message}
          />
        </div>
      )}
      <PackageSearch
        installed={installedPackages}
        selected={selected}
        onSelectedChangeAction={(packages) =>
          form.setValue("packages", packages, {
            shouldDirty: true,
            shouldValidate: true,
          })
        }
      />
      <StepNavigation pending={form.formState.isSubmitting} />
    </form>
  )
}
