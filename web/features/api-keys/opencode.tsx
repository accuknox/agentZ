"use client"

import { useState, useTransition } from "react"
import { Controller, useForm } from "react-hook-form"
import { zodResolver } from "@hookform/resolvers/zod"
import { ArrowUpRight, CircleAlert, KeyRound } from "lucide-react"
import { OpenCode } from "@/components/brand-logos/opencode"
import { LoadingButton } from "@/components/interior/loading-button"
import { SetupCommand } from "@/components/interior/setup-command"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  MultiSelectDropdown,
  type MultiSelectDropdownOption,
} from "@/components/ui/multi-select-dropdown"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { createAPIKeyFormSchema, type CreateAPIKeyFormValues } from "@/lib/validation/api-key"
import { createAPIKeyFormAction } from "./actions"
import { CopyField, ExpiryField, NewSecret } from "./fields"

const connectionTypes = {
  desktop: { label: "OpenCode desktop", hint: "macOS, Windows and Linux" },
  cli: { label: "OpenCode CLI", hint: "Terminal, TUI and scripts" },
}

type ConnectionType = keyof typeof connectionTypes

function ConnectionTypeField({
  value,
  onChange,
}: {
  value: ConnectionType
  onChange: (value: ConnectionType) => void
}) {
  return (
    <Field>
      <FieldLabel htmlFor="opencode-connection-type">Connection type</FieldLabel>
      <Select value={value} onValueChange={(next) => onChange(next as ConnectionType)}>
        <SelectTrigger id="opencode-connection-type" className="w-full">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            {Object.entries(connectionTypes).map(([type, { label, hint }]) => (
              <SelectItem key={type} value={type}>
                <OpenCode aria-hidden className="size-4 shrink-0" />
                {label}
                <span className="text-muted-foreground">{hint}</span>
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectContent>
      </Select>
    </Field>
  )
}

/** OpenCodeKeySetup repeats the setup steps for a key whose secret is no longer shown. */
export function OpenCodeKeySetup({ serverURL }: { serverURL: string }) {
  const [connectionType, setConnectionType] = useState<ConnectionType>("desktop")
  return (
    <>
      <ConnectionTypeField value={connectionType} onChange={setConnectionType} />
      <OpenCodeSetup connectionType={connectionType} serverURL={serverURL} />
    </>
  )
}

function OpenCodeSetup({
  connectionType,
  serverURL,
  secret,
}: {
  connectionType: ConnectionType
  serverURL: string
  secret?: string
}) {
  const [os, setOS] = useState<"unix" | "windows">("unix")
  if (connectionType === "desktop")
    return (
      <>
        <Field>
          <FieldLabel>1. Install OpenCode desktop</FieldLabel>
          <FieldDescription>Available for macOS, Windows and Linux.</FieldDescription>
          <Button variant="outline" asChild className="w-fit">
            <a href="https://opencode.ai/download" target="_blank" rel="noreferrer">
              Download OpenCode
              <ArrowUpRight aria-hidden data-icon="inline-end" />
            </a>
          </Button>
        </Field>
        <Field>
          <FieldLabel>2. Add the server</FieldLabel>
          <FieldDescription>Open Settings, then Servers, then Add server.</FieldDescription>
          <FieldGroup className="gap-3">
            <CopyField id="opencode-server" label="Server address" value={serverURL} />
            {secret ? <CopyField id="opencode-password" label="Password" value={secret} /> : null}
          </FieldGroup>
        </Field>
      </>
    )

  const password = secret ?? "<your key>"
  const connect =
    os === "windows"
      ? `$env:OPENCODE_PASSWORD = "${password}"\nopencode --server ${serverURL}`
      : `export OPENCODE_PASSWORD=${password}\nopencode --server ${serverURL}`
  return (
    <>
      <Field>
        <FieldLabel>1. Install the OpenCode CLI</FieldLabel>
        <Tabs value={os} onValueChange={(next) => setOS(next as typeof os)}>
          <TabsList>
            <TabsTrigger value="unix">macOS and Linux</TabsTrigger>
            <TabsTrigger value="windows">Windows</TabsTrigger>
          </TabsList>
          <TabsContent value="unix">
            <SetupCommand
              command="curl -fsSL https://opencode.ai/install | bash"
              label="Copy install command"
            />
          </TabsContent>
          <TabsContent value="windows">
            <SetupCommand command="npm install -g opencode-ai" label="Copy install command" />
          </TabsContent>
        </Tabs>
      </Field>
      <Field>
        <FieldLabel>2. Start a session</FieldLabel>
        <SetupCommand command={connect} label="Copy connect command" />
        <FieldDescription>
          For scripts, use <code>opencode run --server {serverURL} &quot;…&quot;</code>.
        </FieldDescription>
      </Field>
    </>
  )
}

export function CreateOpenCodeKeySheet({
  workspaceId,
  agentName,
  agentOptions,
  serverURL,
  onClose,
}: {
  workspaceId: string
  agentName: string
  agentOptions: MultiSelectDropdownOption[]
  serverURL: string
  onClose: () => void
}) {
  const [connectionType, setConnectionType] = useState<ConnectionType>("desktop")
  const [secret, setSecret] = useState<string>()
  const [pending, startTransition] = useTransition()
  const form = useForm<CreateAPIKeyFormValues>({
    resolver: zodResolver(createAPIKeyFormSchema),
    defaultValues: {
      type: "agent",
      name: "",
      expiresInDays: "none",
      agentNames: [agentName],
      workflows: [],
    },
  })
  const submit = form.handleSubmit((values) =>
    startTransition(async () => {
      const result = await createAPIKeyFormAction({ workspaceId }, values)
      if (!result.key) {
        form.setError("root", { message: result.error?.message })
        return
      }
      setSecret(result.key.secret)
    })
  )

  return (
    <Sheet open onOpenChange={(open) => !open && !pending && onClose()}>
      <SheetContent size="md">
        <SheetHeader>
          <SheetTitle>{secret ? "Copy your key" : "Create API key"}</SheetTitle>
          <SheetDescription>
            {secret
              ? "This key is shown once. Store it in your password manager."
              : `Chat with ${agentName} from OpenCode on your desktop or terminal.`}
          </SheetDescription>
        </SheetHeader>
        {secret ? (
          <>
            <SheetBody>
              <FieldGroup>
                <NewSecret secret={secret} />
                <OpenCodeSetup
                  connectionType={connectionType}
                  serverURL={serverURL}
                  secret={secret}
                />
              </FieldGroup>
            </SheetBody>
            <SheetFooter>
              <Button variant="outline" onClick={onClose}>
                Done
              </Button>
            </SheetFooter>
          </>
        ) : (
          <form className="flex min-h-0 flex-1 flex-col" onSubmit={submit} noValidate>
            <SheetBody>
              <FieldGroup>
                <ConnectionTypeField value={connectionType} onChange={setConnectionType} />
                <Controller
                  name="name"
                  control={form.control}
                  render={({ field, fieldState }) => (
                    <Field data-invalid={fieldState.invalid}>
                      <FieldLabel htmlFor="api-key-name" required>
                        Name
                      </FieldLabel>
                      <Input
                        id="api-key-name"
                        {...field}
                        aria-invalid={fieldState.invalid}
                        autoComplete="off"
                        maxLength={32}
                        placeholder={connectionType === "cli" ? "e.g. CI" : "e.g. Work laptop"}
                      />
                      <FieldError errors={[fieldState.error]} />
                    </Field>
                  )}
                />
                <Controller
                  name="agentNames"
                  control={form.control}
                  render={({ field, fieldState }) => (
                    <Field data-invalid={fieldState.invalid}>
                      <FieldLabel htmlFor="api-key-agents" required>
                        Agents
                      </FieldLabel>
                      <MultiSelectDropdown
                        id="api-key-agents"
                        invalid={fieldState.invalid}
                        onBlurAction={field.onBlur}
                        onValueChangeAction={field.onChange}
                        options={agentOptions}
                        placeholder="Select Agents"
                        searchPlaceholder="Search agents…"
                        value={field.value}
                      />
                      <FieldError errors={[fieldState.error]} />
                    </Field>
                  )}
                />
                <Controller
                  name="expiresInDays"
                  control={form.control}
                  render={({ field }) => (
                    <ExpiryField value={field.value} onChange={field.onChange} />
                  )}
                />
                {form.formState.errors.root ? (
                  <Alert variant="destructive">
                    <CircleAlert aria-hidden />
                    <AlertDescription>{form.formState.errors.root.message}</AlertDescription>
                  </Alert>
                ) : null}
              </FieldGroup>
            </SheetBody>
            <SheetFooter>
              <LoadingButton pending={pending} type="submit">
                <KeyRound data-icon="inline-start" />
                Create key
              </LoadingButton>
            </SheetFooter>
          </form>
        )}
      </SheetContent>
    </Sheet>
  )
}
