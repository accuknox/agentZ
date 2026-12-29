"use client"
import { SortableList } from "@/components/interior/sortable-list"

import { customAlphabet, nanoid } from "nanoid"
import { Suspense, useId, useState, useTransition } from "react"
import { flushSync } from "react-dom"
import { useRouter, useSearchParams } from "next/navigation"
import { ChevronDown, CircleAlert, Plus, Regex, Save, BrickWallShield } from "lucide-react"
import { GuardrailProviderIcon } from "./provider-shared"
import { toast } from "sonner"
import type {
  GuardrailCheck,
  GuardrailConnection,
  GuardrailPolicy,
  GuardrailPolicyInput,
} from "@/lib/gateway/client"
import { saveGuardrailPolicyAction, type GuardrailActionScope } from "@/features/guardrails/actions"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from "@/components/ui/accordion"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { LoadingButton } from "@/components/interior/loading-button"
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { GuardrailSheetSkeleton } from "./guardrail-sheet-skeleton"
import { unconfirmedSave, useAttempt } from "@/hooks/use-attempt"
import dynamic from "next/dynamic"
import { useForm, useWatch, useFieldArray } from "react-hook-form"
import { zodResolver } from "@hookform/resolvers/zod"
import { zGuardrailPolicyInput } from "@/lib/gateway/client/zod.gen"
import { CheckEditor } from "./check-editor"
const ConnectionSheet = dynamic(() => import("./connection-sheet").then((m) => m.ConnectionSheet))

type PolicyEditorProps = {
  policy?: GuardrailPolicy
  connections: GuardrailConnection[]
  scope: GuardrailActionScope
  basePath?: `/orgs/${string}/guardrails`
  onSaved?: (policy: GuardrailPolicy) => void
  onCancel?: () => void
  canCreateConnection: boolean
}

export function PolicyEditor(props: PolicyEditorProps) {
  const {
    policy,
    connections: initialConnections,
    scope,
    basePath,
    canCreateConnection,
    onSaved,
    onCancel,
  } = props

  const id = useId()
  const attempt = useAttempt()
  const router = useRouter()
  const searchParams = useSearchParams()
  const [name] = useState(
    () => policy?.name ?? `policy-${customAlphabet("abcdefghijklmnopqrstuvwxyz0123456789")(16)}`
  )
  const form = useForm<GuardrailPolicyInput>({
    resolver: zodResolver(zGuardrailPolicyInput),
    defaultValues: {
      name,
      displayName: policy?.displayName ?? "",
      description: policy?.description ?? "",
      checks: policy?.checks ?? [],
    },
  })
  const fields = useFieldArray({ control: form.control, name: "checks", keyName: "key" })
  const checks = useWatch({ control: form.control, name: "checks" })
  const [connections, setConnections] = useState(initialConnections)
  const [addingConnection, setAddingConnection] = useState(false)
  const [editingCheck, setEditingCheck] = useState<string | undefined>(
    policy?.checks.find((check) => check.id === searchParams.get("check"))?.id
  )
  const [pending, startTransition] = useTransition()
  const [error, setError] = useState("")
  const [validationVisible, setValidationVisible] = useState(false)
  const [detailsOpen, setDetailsOpen] = useState(false)
  const readOnly = policy !== undefined && !policy.canModify
  let title = "Add guardrail policy"
  if (policy) title = "Edit guardrail policy"
  if (readOnly) title = "Guardrail policy"

  function close() {
    if (pending) return
    if (onCancel) {
      onCancel()
      return
    }
    if (basePath) router.push(`${basePath}/policies`)
  }

  function addCheck(connection?: GuardrailConnection) {
    // Bedrock can mistake trusted system instructions for prompt injection.
    const check: GuardrailCheck = {
      id: nanoid(),
      name: "",
      phase: "input",
      scopes:
        connection && connection.provider !== "Bedrock"
          ? ["instructions", "conversation"]
          : ["conversation"],
      mode: "enforce",
      failureMode: "closed",
      action: "deny",
      ...(connection
        ? { connection: { scope: connection.scope, name: connection.name } }
        : { regex: { patterns: [] } }),
    }
    fields.append(check, { shouldFocus: false })
    setEditingCheck(check.id)
  }

  return (
    <Sheet
      open
      onOpenChange={(open) => {
        if (!open) close()
      }}
    >
      <SheetContent size="half">
        <SheetHeader>
          <SheetTitle className="flex items-center gap-2">
            <BrickWallShield aria-hidden className="size-4 shrink-0 text-muted-foreground" />
            {title}
          </SheetTitle>
          <SheetDescription className="sr-only">
            Configure checks for model input and output.
          </SheetDescription>
          {policy?.mandatory || readOnly ? (
            <div className="flex flex-wrap items-center gap-2 pt-1">
              {readOnly ? <Badge variant="secondary">Read only</Badge> : null}
              {policy?.mandatory ? (
                <Badge variant="secondary">Required by the organization</Badge>
              ) : null}
            </div>
          ) : null}
        </SheetHeader>
        <form
          className="flex min-h-0 flex-1 flex-col"
          onInvalidCapture={() => setValidationVisible(true)}
          onSubmit={(event) => {
            event.preventDefault()
            setError("")
            const incomplete = checks.find((check) => {
              const connection = connections.find(
                (item) =>
                  item.scope === check.connection?.scope && item.name === check.connection.name
              )
              return (
                !check.name.trim() ||
                (connection?.provider === "Bedrock" &&
                  (!check.guardrailId || !check.guardrailVersion)) ||
                (connection?.provider === "ModelArmor" && !check.template)
              )
            })
            if (incomplete) {
              flushSync(() => {
                setValidationVisible(true)
                setEditingCheck(incomplete.id)
              })
              event.currentTarget
                .querySelector<HTMLElement>('[aria-invalid="true"]:not(:disabled)')
                ?.focus()
              return
            }
            void form.handleSubmit(
              (draft) =>
                startTransition(async () => {
                  const checks = draft.checks.map((check) => {
                    if (!check.regex) return check
                    const patterns = check.regex.patterns?.filter(
                      (pattern) => pattern.trim() !== ""
                    )
                    return { ...check, regex: { ...check.regex, patterns } }
                  })
                  const body = { ...draft, checks }
                  const result = await saveGuardrailPolicyAction(scope, body, {
                    operation: attempt(body),
                    revision: policy?.revision,
                  }).catch(() => undefined)
                  if (!result) {
                    setError(unconfirmedSave)
                    return
                  }
                  if (result.error) {
                    setError(result.error.message)
                    return
                  }
                  toast.success("Policy saved")
                  onSaved?.(result.data)
                  if (basePath) router.push(`${basePath}/policies`)
                  router.refresh()
                }),
              (errors) => {
                const index = checks.findIndex((_, index) => errors.checks?.[index])
                if (index >= 0) setEditingCheck(checks[index]?.id)
                setValidationVisible(true)
                setError(
                  errors.displayName?.message ??
                    errors.description?.message ??
                    "Check the name, scopes and configuration of each check."
                )
              }
            )()
          }}
        >
          <SheetBody className="flex flex-col gap-5">
            {policy?.status.state === "Error" && policy.status.message ? (
              <Alert variant="destructive">
                <CircleAlert aria-hidden />
                <AlertTitle>Policy error</AlertTitle>
                <AlertDescription>{policy.status.message}</AlertDescription>
              </Alert>
            ) : null}
            <Field>
              <FieldLabel htmlFor={`${id}-display`} required>
                Name
              </FieldLabel>
              <Input
                disabled={readOnly || pending}
                id={`${id}-display`}
                maxLength={128}
                {...form.register("displayName")}
                placeholder="Protect sensitive data"
                required
              />
            </Field>
            <section>
              <div className="mb-1 flex items-center justify-between gap-2">
                <h2 className="flex items-center gap-2 text-sm font-medium">
                  Checks
                  <span className="text-xs font-normal text-muted-foreground tabular-nums">
                    {checks.length}
                  </span>
                </h2>
                {!readOnly ? (
                  <DropdownMenu>
                    <DropdownMenuTrigger asChild>
                      <Button
                        disabled={pending || checks.length >= 16}
                        size="sm"
                        type="button"
                        variant="ghost"
                      >
                        <Plus /> Add check <ChevronDown />
                      </Button>
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="end">
                      <DropdownMenuGroup>
                        <DropdownMenuItem onSelect={() => addCheck()}>
                          <Regex /> Regex pattern
                        </DropdownMenuItem>
                        {connections.map((connection) => (
                          <DropdownMenuItem
                            key={`${connection.scope}/${connection.name}`}
                            onSelect={() => addCheck(connection)}
                          >
                            <GuardrailProviderIcon provider={connection.provider} />
                            {connection.displayName}
                          </DropdownMenuItem>
                        ))}
                      </DropdownMenuGroup>
                      {canCreateConnection ? (
                        <>
                          <DropdownMenuSeparator />
                          <DropdownMenuGroup>
                            <DropdownMenuItem onSelect={() => setAddingConnection(true)}>
                              <Plus /> New provider
                            </DropdownMenuItem>
                          </DropdownMenuGroup>
                        </>
                      ) : null}
                    </DropdownMenuContent>
                  </DropdownMenu>
                ) : null}
              </div>
              {checks.length ? (
                <SortableList
                  items={checks.map((check) => check.id)}
                  disabled={readOnly || pending}
                  onStart={() => flushSync(() => setEditingCheck(undefined))}
                  onMove={fields.move}
                >
                  <div>
                    {checks.map((check, index) => (
                      <CheckEditor
                        reorderable={checks.length > 1}
                        check={check}
                        connections={connections}
                        disabled={readOnly || pending}
                        expanded={editingCheck === check.id}
                        index={index}
                        scope={scope}
                        validationVisible={validationVisible}
                        key={check.id}
                        onExpandedChange={(open) => {
                          if (open) {
                            setEditingCheck(check.id)
                            return
                          }
                          setEditingCheck((current) => (current === check.id ? undefined : current))
                        }}
                        onChange={(value) =>
                          form.setValue(`checks.${index}`, value, { shouldDirty: true })
                        }
                        onRemove={() => {
                          fields.remove(index)
                          setEditingCheck(undefined)
                        }}
                      />
                    ))}
                  </div>
                </SortableList>
              ) : (
                <p className="rounded-lg border-2 border-dashed border-muted-foreground/50 p-4 text-center text-sm text-muted-foreground">
                  No checks
                </p>
              )}
            </section>
            <Accordion
              collapsible
              type="single"
              value={detailsOpen ? "details" : ""}
              onValueChange={(value) => setDetailsOpen(value === "details")}
            >
              <AccordionItem value="details">
                <AccordionTrigger>Details</AccordionTrigger>
                <AccordionContent forceMount hidden={!detailsOpen}>
                  <FieldGroup>
                    <Field>
                      <FieldLabel htmlFor={`${id}-description`}>Description</FieldLabel>
                      <Textarea
                        disabled={readOnly || pending}
                        id={`${id}-description`}
                        maxLength={2048}
                        {...form.register("description")}
                        rows={2}
                      />
                    </Field>
                  </FieldGroup>
                </AccordionContent>
              </AccordionItem>
            </Accordion>
            {error ? (
              <Alert variant="destructive">
                <CircleAlert aria-hidden />
                <AlertTitle>Policy not saved</AlertTitle>
                <AlertDescription>{error}</AlertDescription>
              </Alert>
            ) : null}
          </SheetBody>
          {!readOnly ? (
            <SheetFooter>
              <LoadingButton
                disabled={!checks.length}
                pending={pending}
                pendingLabel="Saving..."
                type="submit"
              >
                <Save data-icon="inline-start" />
                {policy ? "Save changes" : "Add policy"}
              </LoadingButton>
            </SheetFooter>
          ) : null}
        </form>
        {addingConnection ? (
          <Suspense
            fallback={<GuardrailSheetSkeleton onClose={() => setAddingConnection(false)} />}
          >
            <ConnectionSheet
              scope={scope}
              onClose={() => setAddingConnection(false)}
              onSaved={(connection) => {
                setConnections((items) => [
                  ...items.filter(
                    (item) => item.scope !== connection.scope || item.name !== connection.name
                  ),
                  connection,
                ])
                addCheck(connection)
              }}
            />
          </Suspense>
        ) : null}
      </SheetContent>
    </Sheet>
  )
}
