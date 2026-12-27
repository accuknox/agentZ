"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import { useTransition, useEffect, useEffectEvent, useState, useId, useRef } from "react"
import { Controller, useForm, useFormState, type Control } from "react-hook-form"
import { zodResolver } from "@hookform/resolvers/zod"
import { Box, Save, Wrench, CircleAlert } from "lucide-react"
import dynamic from "next/dynamic"
import { useRouter } from "next/navigation"
import { AlertDescription, Alert } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { DialogClose, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field"
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group"
import { AgentAvatar, AgentPresence } from "@/components/interior/agent-presence"
import {
  defaultAgentAppearance,
  mascotNames,
  mascotColorNames,
  mascots,
  mascotColors,
} from "./mascots"
import { cn } from "@/lib/utils"
import { presenceStates, type PresenceState } from "@/components/interior/mascot-motion"
import mascotStyles from "@/components/interior/agent-presence.module.css"
import { Input } from "@/components/ui/input"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { Separator } from "@/components/ui/separator"
import { MultiSelectDropdown } from "@/components/ui/multi-select-dropdown"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import { createAgentFormAction, updateAgentFormAction } from "@/features/agents/actions"
import { createAgentSimpleFormSchema, type AgentFormValues } from "@/lib/validation/agent"
import type { FormState } from "@/data/types"
import { resourceKey, resourceOptions } from "@/lib/resource-reference"
import { type ResourceReference, type Sandbox, listSandboxes } from "@/lib/gateway/client"
import { toast } from "sonner"
import type { AgentDialogProps } from "./agent-dialog"
import { infiniteQueryOptions, useInfiniteQuery } from "@tanstack/react-query"
import { browserCall, unwrap } from "@/lib/gateway/call"

const AgentInstructions = dynamic(() => import("./agent-instructions"), {
  loading: () => (
    <div className="form-control overflow-hidden rounded-lg border">
      <div className="min-h-28" />
    </div>
  ),
  ssr: false,
})

function AgentAppearanceFields({
  control,
  disabled,
}: {
  control: Control<AgentFormValues>
  disabled: boolean
}) {
  const id = useId()
  const { errors } = useFormState({ control, name: "appearance" })
  const [preview, setPreview] = useState<PresenceState>("working")

  return (
    <Controller
      name="appearance"
      control={control}
      render={({ field, fieldState }) => {
        const value = field.value
        const character = mascots[value.breed]
        return (
          <Field data-invalid={fieldState.invalid}>
            <div className="flex items-center gap-3 pb-2">
              <AgentPresence
                key={value.breed}
                mascot={value.breed}
                color={value.color}
                state={preview}
                size={76}
              />
              <div className="flex min-w-0 flex-col gap-1">
                <p className="font-medium">
                  {character.name} · {mascotColors[value.color].name}
                </p>
                <Select
                  value={preview}
                  onValueChange={(state) => {
                    const selected = presenceStates.find((p) => p === state)
                    if (selected) setPreview(selected)
                  }}
                >
                  <SelectTrigger
                    aria-label="Preview animation"
                    variant="ghost"
                    size="sm"
                    className="-ml-2 h-7 gap-1 px-2 text-xs text-muted-foreground"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      {presenceStates.map((state) => (
                        <SelectItem key={state} value={state}>
                          {state[0]?.toUpperCase() + state.slice(1)}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
              </div>
            </div>
            <FieldGroup className="gap-5">
              <FieldSet>
                <FieldLegend id={`${id}-mascot`} variant="label">
                  Mascot
                </FieldLegend>
                <RadioGroup
                  aria-labelledby={`${id}-mascot`}
                  value={value.breed}
                  disabled={disabled}
                  className="grid-cols-3 gap-2"
                  onValueChange={(breed) => field.onChange({ ...value, breed })}
                >
                  {mascotNames.map((name) => (
                    <FieldLabel
                      key={name}
                      htmlFor={`${id}-${name}`}
                      className="w-full cursor-pointer flex-col gap-1 rounded-lg border border-border px-1 py-2 text-muted-foreground transition-colors hover:bg-muted/50 has-[:disabled]:pointer-events-none has-[:disabled]:opacity-50 has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-ring has-[[data-state=checked]]:border-primary/60 has-[[data-state=checked]]:bg-muted/50 has-[[data-state=checked]]:text-foreground"
                    >
                      <RadioGroupItem
                        id={`${id}-${name}`}
                        value={name}
                        className="sr-only absolute"
                      />
                      <AgentAvatar appearance={{ breed: name, color: value.color }} size={36} />
                      {mascots[name].name}
                    </FieldLabel>
                  ))}
                </RadioGroup>
              </FieldSet>
              <FieldSet>
                <FieldLegend id={`${id}-color`} variant="label">
                  Color
                </FieldLegend>
                <RadioGroup
                  aria-labelledby={`${id}-color`}
                  value={value.color}
                  disabled={disabled}
                  className="grid-cols-5 justify-items-center gap-2"
                  onValueChange={(color) => field.onChange({ ...value, color })}
                >
                  {mascotColorNames.map((color) => (
                    <FieldLabel
                      key={color}
                      htmlFor={`${id}-${color}`}
                      title={mascotColors[color].name}
                      className="cursor-pointer rounded-full p-1 ring-offset-background transition-shadow hover:ring-2 hover:ring-border has-[:disabled]:pointer-events-none has-[:disabled]:opacity-50 has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-offset-2 has-[:focus-visible]:outline-ring has-[[data-state=checked]]:ring-2 has-[[data-state=checked]]:ring-foreground"
                    >
                      <RadioGroupItem
                        id={`${id}-${color}`}
                        value={color}
                        className="sr-only absolute"
                      />
                      <span
                        className={cn(
                          "size-5 rounded-full border border-foreground/10",
                          mascotStyles.swatch
                        )}
                        style={mascotColors[color].style}
                      />
                      <span className="sr-only">{mascotColors[color].name}</span>
                    </FieldLabel>
                  ))}
                </RadioGroup>
              </FieldSet>
            </FieldGroup>
            <FieldError
              errors={[fieldState.error, errors.appearance?.breed, errors.appearance?.color]}
            />
          </Field>
        )
      }}
    />
  )
}

function SandboxSelect({
  "aria-invalid": ariaInvalid,
  disabled,
  id,
  initialSandboxes,
  initialNextPageToken,
  name,
  onBlurAction,
  onValueChangeAction,
  value,
  workspaceId,
}: {
  "aria-invalid"?: boolean
  disabled?: boolean
  id: string
  initialSandboxes: Sandbox[]
  initialNextPageToken: string
  name: string
  onBlurAction: () => void
  onValueChangeAction: (value: ResourceReference) => void
  value?: ResourceReference
  workspaceId?: string
}) {
  const [sentinel, setSentinel] = useState<HTMLDivElement | null>(null)
  const {
    data,
    hasNextPage,
    fetchNextPage,
    isFetchingNextPage: loading,
    error: failure,
  } = useInfiniteQuery(
    infiniteQueryOptions({
      queryKey: ["agent-sandboxes", workspaceId],
      initialPageParam: "",
      initialData: {
        pages: [{ sandboxes: initialSandboxes, next_page_token: initialNextPageToken }],
        pageParams: [""],
      },
      queryFn: ({ signal, pageParam }) =>
        unwrap<{ sandboxes: Sandbox[]; next_page_token: string }>(
          listSandboxes({
            ...browserCall(workspaceId, signal),
            query: { limit: 50, page_token: pageParam || undefined },
          })
        ),
      getNextPageParam: (page) => page.next_page_token || undefined,
      staleTime: Infinity,
      gcTime: 0,
      retry: false,
    })
  )
  const sandboxes = resourceOptions(data.pages.flatMap((page) => page.sandboxes))
  if (value) sandboxes.set(resourceKey(value), value)
  const error = failure?.message
  const loadNextPage = useEffectEvent(() => {
    if (!loading) void fetchNextPage()
  })
  useEffect(() => {
    if (!sentinel || !hasNextPage) return

    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) loadNextPage()
      },
      { rootMargin: "48px" }
    )
    observer.observe(sentinel)

    return () => observer.disconnect()
  }, [hasNextPage, sentinel])

  return (
    <Select
      value={value ? resourceKey(value) : ""}
      disabled={disabled}
      onValueChange={(key) => {
        const sandbox = sandboxes.get(key)
        if (sandbox) onValueChangeAction(sandbox)
      }}
      name={name}
    >
      <SelectTrigger id={id} onBlur={onBlurAction} aria-invalid={ariaInvalid} className="w-full">
        <SelectValue placeholder="Select a sandbox" />
      </SelectTrigger>
      <SelectContent className="max-h-72">
        <SelectGroup>
          {Array.from(sandboxes, ([key, sandbox]) => (
            <SelectItem key={key} value={key}>
              <Box />
              {sandbox.name}
              <span className="text-muted-foreground">{sandbox.scope}</span>
            </SelectItem>
          ))}
        </SelectGroup>
        {hasNextPage ? (
          <div
            ref={setSentinel}
            className="flex items-center gap-2 px-2 py-1.5 text-xs text-muted-foreground"
          >
            {loading ? <Spinner aria-hidden="true" /> : null}
            {loading ? "Loading sandboxes…" : "Scroll for more sandboxes"}
          </div>
        ) : null}
        {error ? (
          <Alert variant="destructive" className="px-2 py-1.5">
            <CircleAlert aria-hidden="true" />
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        ) : null}
      </SelectContent>
    </Select>
  )
}

export default function AgentForm({
  actionScope,
  sandboxes,
  immutableSkills,
  initialNextSandboxPageToken,
  agent,
  onCloseAction,
}: Omit<AgentDialogProps, "open" | "onOpenChangeAction"> & {
  onCloseAction: () => void
}) {
  const router = useRouter()
  const active = useRef(false)
  useEffect(() => {
    active.current = true
    return () => {
      active.current = false
    }
  }, [])
  const hasSandboxes = sandboxes.length > 0
  const sandbox = agent?.sandbox ?? sandboxes[0]
  const defaultValues = {
    name: agent?.name ?? "",
    appearance: agent?.appearance ?? defaultAgentAppearance,
    autoArchiveHours: agent?.auto_archive_hours ?? 0,
    sandbox: sandbox && { scope: sandbox.scope, name: sandbox.name },
    skills: agent?.skills ?? [],
    browserEnabled: agent?.browser.enabled ?? false,
    memoryEnabled: actionScope.workspaceType !== "coding" && (agent?.memory.enabled ?? false),
    instruction: agent?.opencode?.instruction ?? "",
    overrideBaseInstructions: agent?.opencode?.override_base_instructions ?? false,
  }
  const form = useForm<AgentFormValues>({
    resolver: zodResolver(createAgentSimpleFormSchema),
    mode: "onSubmit",
    reValidateMode: "onBlur",
    defaultValues,
  })
  const [isPending, startTransition] = useTransition()
  const skills = resourceOptions([...immutableSkills, ...defaultValues.skills])
  // The agent keeps updating behind the form. Save against what was opened.
  const [revision] = useState(agent?.revision)
  const attempt = useRef<{ draft: string; id: string } | null>(null)

  const submit = (values: AgentFormValues) => {
    startTransition(async () => {
      // Retrying an unchanged draft resolves the first attempt.
      const draft = JSON.stringify(values)
      if (attempt.current?.draft !== draft) attempt.current = { draft, id: crypto.randomUUID() }
      const { id } = attempt.current
      let result: FormState
      try {
        result = agent
          ? await updateAgentFormAction(actionScope, agent.name, values, id, revision)
          : await createAgentFormAction(actionScope, values, id)
      } catch {
        result = {
          error: {
            code: "network_error",
            message: "Save unconfirmed. Try again to check whether it was saved.",
          },
        }
      }
      // Only an unconfirmed save may resolve to its first attempt.
      const unconfirmed = ["network_error", "configuration_unavailable"]
      if (result.error && !unconfirmed.includes(result.error.code)) attempt.current = null
      // A save can finish after dismissal and must not close a newly opened form.
      if (!active.current) return
      if (result.error) {
        const messages = new Map<keyof AgentFormValues | "root", string[]>()
        const errors = result.error.errors?.length
          ? result.error.errors
          : [{ field: "", message: result.error.message }]
        for (const error of errors) {
          let field: keyof AgentFormValues | "root"
          switch (error.field.split(/[.[]/, 1)[0]) {
            case "name":
              field = agent ? "root" : "name"
              break
            case "auto_archive_hours":
            case "autoArchiveHours":
              field = "autoArchiveHours"
              break
            case "appearance":
              field = "appearance"
              break
            case "skills":
              field = "skills"
              break
            case "sandbox":
              field = "sandbox"
              break
            case "browser":
            case "browserEnabled":
              field = "browserEnabled"
              break
            case "memory":
            case "memoryEnabled":
              field = actionScope.workspaceType === "coding" ? "root" : "memoryEnabled"
              break
            case "opencode":
            case "instruction":
              field = "instruction"
              break
            default:
              field = "root"
          }
          const message =
            field === "root" && error.field ? `${error.field}: ${error.message}` : error.message
          messages.set(field, [...(messages.get(field) ?? []), message])
        }
        for (const [field, errors] of messages) {
          form.setError(field, {
            type: "server",
            message: field === "root" ? errors.join("\n") : errors[0],
            types: { server: errors },
          })
        }
      }
      if (result.success) {
        toast.success(agent ? "Agent updated" : "Agent created")
        onCloseAction()
        router.refresh()
      }
    })
  }

  return (
    <>
      <DialogHeader className="shrink-0 px-5 py-4">
        <DialogTitle>{agent ? "Update agent" : "New agent"}</DialogTitle>
      </DialogHeader>
      <form
        id="agent-form-simple"
        onSubmit={(event) => void form.handleSubmit(submit)(event)}
        className="relative grid min-h-0 overflow-y-auto overscroll-contain md:grid-cols-[minmax(0,1fr)_18rem]"
        noValidate
      >
        <FieldGroup className="min-w-0 gap-4 px-5 pb-4">
          <FieldGroup className="grid gap-4 sm:grid-cols-2">
            {!agent ? (
              <Controller
                name="name"
                control={form.control}
                render={({ field, fieldState }) => (
                  <Field data-invalid={fieldState.invalid}>
                    <FieldLabel htmlFor="agent-form-name" required>
                      Agent name
                    </FieldLabel>
                    <Input
                      id="agent-form-name"
                      name={field.name}
                      ref={field.ref}
                      value={field.value}
                      onBlur={field.onBlur}
                      onChange={field.onChange}
                      aria-invalid={fieldState.invalid}
                      aria-required="true"
                      placeholder="coding-agent"
                      aria-describedby="agent-form-name-error"
                    />
                    {fieldState.invalid && (
                      <FieldError errors={[fieldState.error]} id="agent-form-name-error" />
                    )}
                  </Field>
                )}
              />
            ) : (
              <Field>
                <FieldLabel htmlFor="agent-form-name-readonly">Agent name</FieldLabel>
                <Input id="agent-form-name-readonly" value={agent.name} disabled />
              </Field>
            )}
            <Controller
              name="sandbox"
              control={form.control}
              render={({ field, fieldState }) => (
                <Field data-invalid={fieldState.invalid}>
                  <FieldLabel htmlFor="agent-form-sandbox" required>
                    Sandbox
                  </FieldLabel>
                  <SandboxSelect
                    disabled={!hasSandboxes}
                    id="agent-form-sandbox"
                    name={field.name}
                    value={field.value}
                    initialSandboxes={sandboxes}
                    initialNextPageToken={initialNextSandboxPageToken}
                    workspaceId={actionScope.workspaceId}
                    onBlurAction={field.onBlur}
                    onValueChangeAction={field.onChange}
                    aria-invalid={fieldState.invalid}
                  />
                  {!hasSandboxes ? (
                    <FieldDescription>
                      <button
                        type="button"
                        className="text-foreground underline"
                        onClick={() => {
                          onCloseAction()
                          router.push(`${actionScope.workspacePath}/sandboxes/new`)
                        }}
                      >
                        Create a sandbox
                      </button>{" "}
                      before continuing.
                    </FieldDescription>
                  ) : null}
                  {fieldState.invalid && (
                    <FieldError
                      errors={[
                        fieldState.error,
                        form.formState.errors.sandbox?.name,
                        form.formState.errors.sandbox?.scope,
                      ]}
                    />
                  )}
                </Field>
              )}
            />
          </FieldGroup>
          <Controller
            name="skills"
            control={form.control}
            render={({ field, fieldState }) => (
              <Field data-invalid={fieldState.invalid}>
                <FieldLabel htmlFor="agent-form-skills">Immutable skills</FieldLabel>
                <MultiSelectDropdown
                  id="agent-form-skills"
                  invalid={fieldState.invalid}
                  options={Array.from(skills, ([value, skill]) => ({
                    icon: Wrench,
                    label: skill.name,
                    badge: skill.scope,
                    value,
                  }))}
                  value={field.value.map(resourceKey)}
                  placeholder="Select skills"
                  emptyMessage="No immutable skills"
                  onBlurAction={field.onBlur}
                  onValueChangeAction={(values) => {
                    field.onChange(
                      Array.from(skills)
                        .filter(([key]) => values.includes(key))
                        .map(([, skill]) => skill)
                    )
                  }}
                  aria-describedby="agent-form-skills-error"
                />
                {fieldState.invalid && (
                  <FieldError
                    errors={[
                      fieldState.error,
                      ...field.value.flatMap((_, index) => [
                        form.formState.errors.skills?.[index]?.name,
                        form.formState.errors.skills?.[index]?.scope,
                      ]),
                    ]}
                    id="agent-form-skills-error"
                  />
                )}
              </Field>
            )}
          />
          <Controller
            name="instruction"
            control={form.control}
            render={({ field, fieldState }) => {
              const length = Array.from(field.value).length
              const maxLength = 32000
              return (
                <Field data-invalid={fieldState.invalid}>
                  <FieldLabel>Custom instructions</FieldLabel>
                  <AgentInstructions
                    defaultMarkdown={field.value}
                    markdown={field.value}
                    editorRef={field.ref}
                    onBlurAction={field.onBlur}
                    onChangeAction={field.onChange}
                    readOnly={isPending}
                  />
                  <div
                    className="text-right text-xs text-muted-foreground tabular-nums data-[over-limit=true]:text-destructive"
                    data-over-limit={length > maxLength}
                    aria-label="Instruction character count"
                  >
                    {length.toLocaleString("en-US")} / {maxLength.toLocaleString("en-US")}
                  </div>
                  {fieldState.invalid && <FieldError errors={[fieldState.error]} />}
                </Field>
              )
            }}
          />
          <Controller
            name="overrideBaseInstructions"
            control={form.control}
            render={({ field }) => (
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="agent-form-override-base">
                    Override base instructions
                  </FieldLabel>
                  <FieldDescription id="agent-form-override-base-description">
                    Use only your custom instructions for how the agent behaves. It keeps what it
                    needs to work on AgentZ.
                  </FieldDescription>
                </FieldContent>
                <Switch
                  id="agent-form-override-base"
                  ref={field.ref}
                  checked={field.value}
                  onBlur={field.onBlur}
                  onCheckedChange={field.onChange}
                  disabled={isPending}
                  aria-describedby="agent-form-override-base-description"
                />
              </Field>
            )}
          />
          <FieldSet className="-mx-5 gap-0">
            <FieldLegend className="sr-only">Behavior</FieldLegend>
            <Separator className="bg-border" />
            <FieldGroup className="gap-4 px-5 pt-4">
              <Controller
                name="browserEnabled"
                control={form.control}
                render={({ field }) => (
                  <Field orientation="horizontal">
                    <FieldContent>
                      <FieldLabel htmlFor="browser-use">Browser use</FieldLabel>
                      <FieldDescription>
                        Everyone who can use this agent shares its browser profiles and sign-ins.
                      </FieldDescription>
                    </FieldContent>
                    <Switch
                      id="browser-use"
                      checked={field.value}
                      onCheckedChange={field.onChange}
                      disabled={isPending}
                    />
                  </Field>
                )}
              />
              {actionScope.workspaceType !== "coding" && (
                <Controller
                  name="memoryEnabled"
                  control={form.control}
                  render={({ field, fieldState }) => (
                    <Field orientation="horizontal" data-invalid={fieldState.invalid}>
                      <FieldContent>
                        <FieldLabel htmlFor="agent-form-memory">Persistent memory</FieldLabel>
                        <FieldDescription id="agent-form-memory-description">
                          Remember facts across chats.
                        </FieldDescription>
                        <FieldError errors={[fieldState.error]} />
                      </FieldContent>
                      <Switch
                        id="agent-form-memory"
                        ref={field.ref}
                        checked={field.value}
                        onBlur={field.onBlur}
                        onCheckedChange={field.onChange}
                        disabled={isPending}
                        aria-label="Enable persistent memory"
                        aria-invalid={fieldState.invalid}
                        aria-describedby="agent-form-memory-description"
                      />
                    </Field>
                  )}
                />
              )}
              <Controller
                control={form.control}
                name="autoArchiveHours"
                render={({ field, fieldState }) => (
                  <Field orientation="horizontal" data-invalid={fieldState.invalid}>
                    <FieldContent>
                      <FieldLabel htmlFor="autoArchiveHours">Auto-archive idle chats</FieldLabel>
                      <FieldDescription id="agent-form-archive-description">
                        0 to disable auto-archiving.
                      </FieldDescription>
                      <FieldError errors={[fieldState.error]} />
                    </FieldContent>
                    <InputGroup className="w-28 shrink-0" data-disabled={isPending}>
                      <InputGroupInput
                        id="autoArchiveHours"
                        name={field.name}
                        type="number"
                        min={0}
                        max={8760}
                        step={1}
                        value={field.value}
                        onChange={(event) =>
                          field.onChange(event.target.value === "" ? 0 : event.target.valueAsNumber)
                        }
                        onBlur={field.onBlur}
                        ref={field.ref}
                        disabled={isPending}
                        aria-invalid={fieldState.invalid}
                        aria-describedby="agent-form-archive-description"
                      />
                      <InputGroupAddon align="inline-end">hrs</InputGroupAddon>
                    </InputGroup>
                  </Field>
                )}
              />
            </FieldGroup>
          </FieldSet>
        </FieldGroup>
        <aside className="min-w-0 border-t p-5 md:border-t-0 md:border-l md:pt-0">
          <AgentAppearanceFields control={form.control} disabled={isPending} />
        </aside>
      </form>
      {form.formState.errors.root ? (
        <Alert variant="destructive" className="mx-5 mb-4 w-auto">
          <CircleAlert aria-hidden="true" />
          <AlertDescription className="whitespace-pre-line">
            {form.formState.errors.root.message}
          </AlertDescription>
        </Alert>
      ) : null}
      <DialogFooter className="m-0 shrink-0 px-5 py-3">
        <DialogClose asChild>
          <Button type="button" variant="outline" disabled={isPending}>
            Cancel
          </Button>
        </DialogClose>
        <LoadingButton
          pending={isPending}
          type="submit"
          form="agent-form-simple"
          disabled={isPending || !hasSandboxes}
        >
          <Save data-icon="inline-start" />
          {agent ? "Update agent" : "Create agent"}
        </LoadingButton>
      </DialogFooter>
    </>
  )
}
