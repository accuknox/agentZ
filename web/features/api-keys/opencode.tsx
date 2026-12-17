"use client"

import { useState, useTransition, type FormEvent } from "react"
import { useForm } from "react-hook-form"
import { zodResolver } from "@hookform/resolvers/zod"
import { ArrowUpRight, CircleAlert, KeyRound, Plus, ScanLine } from "lucide-react"
import { OpenCode } from "@/components/brand-logos/opencode"
import { LoadingButton } from "@/components/interior/loading-button"
import { SetupCommand } from "@/components/interior/setup-command"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field"
import type { MultiSelectDropdownOption } from "@/components/ui/multi-select-dropdown"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectLabel,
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
import type { APIKeyRow } from "@/data/api-key.queries"
import { openCodePairingMinutes } from "@/lib/api-key-config"
import { createAPIKeyFormSchema, type CreateAPIKeyFormValues } from "@/lib/validation/api-key"
import { createAPIKeyFormAction, setAPIKeyTargetsAction } from "./actions"
import { CopyField, CreateKeyFields, NewSecret } from "./fields"
import { MobileKeySetup, MobilePairing, type Pairing } from "./opencode-mobile"
import { createOpenCodePairingAction } from "./pairing"

const connectionTypes = {
  mobile: { label: "OpenCode mobile", hint: "iOS and Android", placeholder: "e.g. Work phone" },
  desktop: {
    label: "OpenCode desktop",
    hint: "macOS, Windows and Linux",
    placeholder: "e.g. Work laptop",
  },
  cli: { label: "OpenCode CLI", hint: "Terminal, TUI and scripts", placeholder: "e.g. CI" },
}

type ConnectionType = keyof typeof connectionTypes

type CreateSheetState =
  | { phase: "form" }
  | { phase: "pairing"; pairing: Pairing }
  | { phase: "done"; key: { name: string }; secret?: string }

function ConnectionTypeField({
  value,
  disabled,
  mobileURL,
  onChange,
}: {
  value: ConnectionType
  disabled?: boolean
  mobileURL?: string
  onChange: (value: ConnectionType) => void
}) {
  return (
    <Field>
      <FieldLabel htmlFor="opencode-connection-type">Connection type</FieldLabel>
      <Select
        disabled={disabled}
        value={value}
        onValueChange={(next) => onChange(next as ConnectionType)}
      >
        <SelectTrigger id="opencode-connection-type" className="w-full">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            {Object.entries(connectionTypes)
              .filter(([type]) => type !== "mobile" || mobileURL)
              .map(([type, { label, hint }]) => (
                <SelectItem key={type} value={type}>
                  <OpenCode aria-hidden className="size-4 shrink-0" />
                  {label}
                  <span className="text-muted-foreground">{hint}</span>
                </SelectItem>
              ))}
          </SelectGroup>
        </SelectContent>
      </Select>
      {!mobileURL ? (
        <FieldDescription>
          Mobile needs an OpenCode hostname. Ask an administrator to set one up.
        </FieldDescription>
      ) : null}
    </Field>
  )
}

/** OpenCodeKeySetup repeats the setup steps for a key whose secret is no longer shown. */
export function OpenCodeKeySetup({
  serverURL,
  mobileURL,
  agentName,
}: {
  serverURL: string
  mobileURL?: string
  agentName: string
}) {
  const [connectionType, setConnectionType] = useState<ConnectionType>("desktop")
  return (
    <>
      <ConnectionTypeField
        value={connectionType}
        mobileURL={mobileURL}
        onChange={setConnectionType}
      />
      {connectionType === "mobile" && mobileURL ? (
        <MobileKeySetup mobileURL={mobileURL} agentName={agentName} />
      ) : (
        <OpenCodeSetup connectionType={connectionType} serverURL={serverURL} />
      )}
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
          For scripts, use{" "}
          <code className="break-all">opencode run --server {serverURL} &quot;…&quot;</code>.
        </FieldDescription>
      </Field>
    </>
  )
}

function reaches(key: APIKeyRow, agentName: string) {
  return key.targets.some((target) => target.agentName === agentName)
}

function KeySourceField({
  agentName,
  ownKeys,
  existing,
  onChange,
  onOpen,
}: {
  agentName: string
  ownKeys: APIKeyRow[]
  existing?: APIKeyRow
  onChange: (value: string) => void
  onOpen: () => void
}) {
  return (
    <Field>
      <FieldLabel htmlFor="api-key-source">Key</FieldLabel>
      <Select
        value={existing?.id ?? "new"}
        onValueChange={onChange}
        onOpenChange={(open) => open && onOpen()}
      >
        <SelectTrigger id="api-key-source" className="w-full">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            <SelectItem value="new">
              <Plus />
              Create a new key
            </SelectItem>
          </SelectGroup>
          {ownKeys.length ? (
            <SelectGroup>
              <SelectLabel>Your keys</SelectLabel>
              {ownKeys.map((key) => (
                <SelectItem key={key.id} value={key.id}>
                  <OpenCode aria-hidden className="size-4 shrink-0" />
                  {key.name}
                  <span className="text-muted-foreground">
                    {reaches(key, agentName)
                      ? `Already reaches ${agentName}`
                      : key.targets.length === 1
                        ? "1 Agent"
                        : `${key.targets.length} Agents`}
                  </span>
                </SelectItem>
              ))}
            </SelectGroup>
          ) : null}
        </SelectContent>
      </Select>
      {existing && !reaches(existing, agentName) ? (
        <FieldDescription>
          {agentName} is added to {existing.name}. The key stays the same.
        </FieldDescription>
      ) : null}
    </Field>
  )
}

function SubmitLabel({
  mobile,
  existing,
  agentName,
}: {
  mobile: boolean
  existing?: APIKeyRow
  agentName: string
}) {
  if (mobile) {
    return (
      <>
        <ScanLine data-icon="inline-start" />
        Show QR code
      </>
    )
  }
  if (!existing) {
    return (
      <>
        <KeyRound data-icon="inline-start" />
        Create key
      </>
    )
  }
  if (reaches(existing, agentName)) return "Show setup steps"
  return (
    <>
      <Plus data-icon="inline-start" />
      Add {agentName}
    </>
  )
}

export function CreateOpenCodeKeySheet({
  workspaceId,
  agentName,
  agentOptions,
  keys,
  mobileURL,
  serverURL,
  onClose,
}: {
  workspaceId: string
  agentName: string
  agentOptions: MultiSelectDropdownOption[]
  keys: APIKeyRow[]
  mobileURL?: string
  serverURL: string
  onClose: () => void
}) {
  const [connectionType, setConnectionType] = useState<ConnectionType>("desktop")
  const [source, setSource] = useState("new")
  const [state, setState] = useState<CreateSheetState>({ phase: "form" })
  const [pending, startTransition] = useTransition()
  const [checkedAt, setCheckedAt] = useState(Date.now)
  const mobile = connectionType === "mobile"
  const ownKeys = keys.filter(
    (key) => key.owned && (!key.expiresAt || key.expiresAt.getTime() > checkedAt)
  )
  const existing = mobile ? undefined : ownKeys.find((key) => key.id === source)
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
  const create = form.handleSubmit((values) =>
    startTransition(async () => {
      if (mobile) {
        const { name, expiresInDays } = values
        const startedAt = Date.now()
        const result = await createOpenCodePairingAction(
          { workspaceId },
          { agentName, name, expiresInDays }
        )
        if (result.error) {
          setState({ phase: "form" })
          form.setError("root", { message: result.error.message })
          return
        }
        setState({
          phase: "pairing",
          pairing: { code: result.code, url: result.url, name, startedAt },
        })
        return
      }
      const result = await createAPIKeyFormAction({ workspaceId }, values)
      if (!result.key) {
        form.setError("root", { message: result.error?.message })
        return
      }
      setState({ phase: "done", key: { name: values.name }, secret: result.key.secret })
    })
  )
  const extend = (key: APIKeyRow) =>
    startTransition(async () => {
      const agentNames = new Set([...key.targets.map((target) => target.agentName), agentName])
      const result = await setAPIKeyTargetsAction(
        { workspaceId },
        {
          keyID: key.id,
          previous: key.targets,
          targets: [...agentNames].map((name) => ({ agentName: name, workflowName: "" })),
        }
      )
      if (result.error) {
        form.setError("root", { message: result.error.message })
        return
      }
      setState({ phase: "done", key })
    })
  const submit = (event: FormEvent<HTMLFormElement>) => {
    if (!existing) return void create(event)
    event.preventDefault()
    extend(existing)
  }

  let title = "Create API key"
  let description = `Chat with ${agentName} from OpenCode.`
  if (state.phase === "pairing") {
    title = "Scan with OpenCode"
    description = `The code works once and expires in ${openCodePairingMinutes} minutes. Your key never appears on screen.`
  }
  if (state.phase === "done" && state.secret) {
    title = "Copy your key"
    description = "This key is shown once. Store it in your password manager."
  }
  if (state.phase === "done" && !state.secret) {
    title = `${state.key.name} can reach ${agentName}`
    description = "Use the key you saved when you created it."
  }

  return (
    <Sheet open onOpenChange={(open) => !open && !pending && onClose()}>
      <SheetContent size="md">
        <SheetHeader>
          <SheetTitle>{title}</SheetTitle>
          <SheetDescription>{description}</SheetDescription>
        </SheetHeader>
        {state.phase === "pairing" ? (
          <MobilePairing
            key={state.pairing.startedAt}
            pairing={state.pairing}
            pending={pending}
            onRenew={create}
            onClose={onClose}
          />
        ) : state.phase === "done" ? (
          <>
            <SheetBody>
              <FieldGroup>
                {state.secret ? <NewSecret secret={state.secret} /> : null}
                <OpenCodeSetup
                  connectionType={connectionType}
                  serverURL={serverURL}
                  secret={state.secret}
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
                <ConnectionTypeField
                  value={connectionType}
                  disabled={pending}
                  mobileURL={mobileURL}
                  onChange={(next) => {
                    if (next === "mobile") form.setValue("agentNames", [agentName])
                    setConnectionType(next)
                  }}
                />
                {mobile ? null : (
                  <KeySourceField
                    agentName={agentName}
                    ownKeys={ownKeys}
                    existing={existing}
                    onChange={setSource}
                    onOpen={() => setCheckedAt(Date.now())}
                  />
                )}
                {existing ? null : (
                  <CreateKeyFields
                    control={form.control}
                    placeholder={connectionTypes[connectionType].placeholder}
                    options={mobile ? undefined : agentOptions}
                    description={
                      mobile
                        ? `Each phone gets its own key for ${agentName}, so you can revoke it separately.`
                        : undefined
                    }
                  />
                )}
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
                <SubmitLabel mobile={mobile} existing={existing} agentName={agentName} />
              </LoadingButton>
            </SheetFooter>
          </form>
        )}
      </SheetContent>
    </Sheet>
  )
}
