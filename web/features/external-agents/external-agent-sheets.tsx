import { loadAgents } from "./agent-query"
import { useState, useTransition } from "react"
import { Controller, useForm, useWatch } from "react-hook-form"
import { zodResolver } from "@hookform/resolvers/zod"
import type { z } from "zod"
import { queryOptions, useQuery } from "@tanstack/react-query"
import {
  ArrowUpRight,
  Activity,
  CalendarDays,
  Fingerprint,
  Unplug,
  CircleAlert,
  Info,
} from "lucide-react"
import { toast } from "sonner"
import { AdministrationState } from "@/components/administration"
import { useUnsupported } from "@/components/cluster-features"
import { LensSourceIcon } from "@/components/lens-source-options"
import { UserAvatar } from "@/components/ui/avatar"
import { TruncatedText } from "@/components/ui/tooltip"
import { Button } from "@/components/ui/button"
import { CopyButton } from "@/components/interior/copy-button"
import { SetupCommand } from "@/components/interior/setup-command"
import { RequestError } from "@/components/request-error"
import { LoadingButton } from "@/components/interior/loading-button"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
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
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { RelativeDateTime } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { CopilotStudio } from "./copilot-studio"
import { agentKinds } from "./agent-kinds"
import { GuardrailsPanel } from "@/features/guardrails/guardrails-panel"
import { ApplicationAccessDetails } from "@/features/applications/application-access-sheet"
import { externalAgentInput } from "@/lib/validation/delegation"
import type { CopilotStudioEnvironment, ExternalAgent } from "@/data/external-agents"
import { Skeleton } from "@/components/ui/skeleton"
import type { OrganizationSummary } from "@/data/organizations"
import { type CopilotStudioIntegration, type Workspace } from "@/lib/gateway/client"
import { createExternalAgentAction, changeExternalAgentAction } from "./actions"

const agentKindOptions = Object.keys(agentKinds) as (keyof typeof agentKinds)[]

export type ExternalAgentEditorState =
  | { kind: "new" }
  | { kind: "agent"; agent: ExternalAgent }
  | { kind: "copilot-studio"; environment: CopilotStudioEnvironment }

export function ExternalAgentDetails({
  clientId,
  orgSlug,
  workspaceSlug,
  workspace,
  organization,
  initialAgent,
  onClose,
}: {
  clientId: string
  orgSlug: string
  workspaceSlug: string
  workspace: Workspace
  organization: OrganizationSummary
  initialAgent?: ExternalAgent
  onClose: () => void
}) {
  const query = useQuery(
    queryOptions({
      queryKey: ["externalAgentDetails", orgSlug, workspaceSlug, workspace.id, clientId],
      meta: { externalAgentScope: `${orgSlug}/${workspaceSlug}` },
      queryFn: async ({ signal }) => {
        const { agents } = await loadAgents(orgSlug, workspaceSlug, signal, [clientId])
        if (!agents.length) throw new Error("Agent unavailable.")
        return agents[0]
      },
      placeholderData: initialAgent,
      retry: false,
    })
  )
  const selected = query.data
  const showGuardrails =
    (organization.superadmin || workspace.capabilities.administer) && selected?.connected
  return (
    <Sheet
      open
      onOpenChange={(open) => {
        if (!open) onClose()
      }}
    >
      <SheetContent size="md" aria-describedby={undefined}>
        {selected ? (
          <>
            <SheetHeader>
              <SheetTitle className="flex min-w-0 items-center gap-3">
                <LensSourceIcon kind={selected.kind} className="size-5 shrink-0" />
                <span className="truncate">{selected.name}</span>
              </SheetTitle>
            </SheetHeader>
            <Tabs
              defaultValue="setup"
              className="min-h-0 flex-1 gap-4 overflow-y-auto overscroll-contain"
            >
              <TabsList className="mx-4 w-auto shrink-0">
                <TabsTrigger value="setup">
                  {selected.kind === "microsoft-copilot-studio" ? "Connection" : "Setup"}
                </TabsTrigger>
                {selected.kind !== "microsoft-copilot-studio" ? (
                  <TabsTrigger value="access">Access</TabsTrigger>
                ) : null}
                {showGuardrails ? <TabsTrigger value="guardrails">Guardrails</TabsTrigger> : null}
              </TabsList>
              <TabsContent value="setup" className="flex-none">
                <AgentSetup agent={selected} />
              </TabsContent>
              <TabsContent value="access" className="flex-none">
                {selected.connected ? (
                  <ApplicationAccessDetails
                    workspaceScoped
                    identity={
                      <div className="flex min-w-0 items-center gap-2">
                        <UserAvatar {...selected.user} />
                        <TruncatedText value={selected.user.email} />
                      </div>
                    }
                    application={{
                      clientId: selected.clientId,
                      name: selected.name,
                      owner: organization.name,
                      scopes: selected.scopes,
                      createdAt: selected.connectedAt ?? selected.createdAt,
                      access:
                        selected.selection.models.length || selected.selection.mcp.length
                          ? [
                              {
                                organizationId: organization.id,
                                organization: organization.name,
                                selection: selected.selection,
                              },
                            ]
                          : [],
                    }}
                    workspaces={{ [workspace.id]: workspace.name }}
                  />
                ) : (
                  <Empty>
                    <EmptyHeader>
                      <EmptyMedia variant="icon">
                        <Unplug aria-hidden="true" />
                      </EmptyMedia>
                      <EmptyTitle>No access granted</EmptyTitle>
                      <EmptyDescription>
                        Sign in to choose models and MCP tools for this agent.
                      </EmptyDescription>
                    </EmptyHeader>
                  </Empty>
                )}
              </TabsContent>
              {showGuardrails ? (
                <TabsContent className="flex-none" value="guardrails">
                  <GuardrailsPanel
                    subject={{
                      kind: "external-agent",
                      workspaceId: workspace.id,
                      orgSlug,
                      workspaceSlug,
                      clientId: selected.clientId,
                    }}
                  />
                </TabsContent>
              ) : null}
            </Tabs>
          </>
        ) : query.error ? (
          <>
            <SheetHeader>
              <SheetTitle>Agent unavailable</SheetTitle>
            </SheetHeader>
            <RequestError
              title="Agent unavailable"
              description={query.error.message}
              onRetry={async () => {
                await query.refetch()
              }}
            />
          </>
        ) : (
          <div
            role="status"
            aria-label="Loading agent"
            className="flex min-h-0 flex-1 flex-col gap-4"
          >
            <SheetHeader>
              <SheetTitle className="flex min-w-0 items-center gap-3">
                <Skeleton className="size-5 shrink-0" />
                <Skeleton className="h-6 w-48" />
              </SheetTitle>
            </SheetHeader>
            <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto overscroll-contain">
              <Skeleton className="mx-4 h-8 w-auto shrink-0 rounded-lg" />
              <FieldGroup className="p-4 pt-0" aria-hidden>
                <Field>
                  <FieldLabel>
                    <Fingerprint aria-hidden className="size-4 text-muted-foreground" />
                    Agent ID
                  </FieldLabel>
                  <div className="flex items-center gap-2">
                    <Skeleton className="h-8 flex-1 rounded-lg" />
                    <Skeleton className="size-6 shrink-0 rounded-lg" />
                  </div>
                </Field>
                <FieldGroup className="grid grid-cols-2">
                  {[
                    { label: "Last active", Icon: Activity },
                    { label: "Added", Icon: CalendarDays },
                  ].map(({ label, Icon }) => (
                    <Field key={label}>
                      <FieldLabel>
                        <Icon aria-hidden className="size-4 text-muted-foreground" />
                        {label}
                      </FieldLabel>
                      <Skeleton className="h-5 w-24" />
                    </Field>
                  ))}
                </FieldGroup>
              </FieldGroup>
            </div>
          </div>
        )}
      </SheetContent>
    </Sheet>
  )
}

export function ExternalAgentEditor({
  editor,
  workspace,
  canManageCopilotStudio,
  orgSlug,
  workspaceSlug,
  onClose,
  onSaved,
}: {
  editor: ExternalAgentEditorState
  workspace: Workspace
  canManageCopilotStudio: boolean
  orgSlug: string
  workspaceSlug: string
  onClose: () => void
  onSaved: (clientId: string) => void
}) {
  const agent = editor.kind === "agent" ? editor.agent : undefined
  const kinds = workspace.installation_id
    ? agentKindOptions.filter((kind) => kind !== "microsoft-copilot-studio")
    : agentKindOptions
  const [createdConnection, setCreatedConnection] =
    useState<Pick<CopilotStudioIntegration, "id" | "name">>()
  const environment =
    createdConnection ?? (editor.kind === "copilot-studio" ? editor.environment : undefined)
  const form = useForm<z.infer<typeof externalAgentInput>>({
    resolver: zodResolver(externalAgentInput),
    defaultValues: {
      name: agent?.name ?? "",
      kind: environment ? "microsoft-copilot-studio" : (agent?.kind ?? "codex"),
    },
  })
  const kind = useWatch({ control: form.control, name: "kind" })
  const [pending, startTransition] = useTransition()
  const studio = !agent && kind === "microsoft-copilot-studio"
  return (
    <Sheet
      open
      onOpenChange={(open) => {
        if (!open && !pending) onClose()
      }}
    >
      <SheetContent size="md">
        <SheetHeader>
          <SheetTitle>
            {agent ? "Rename agent" : (environment?.name ?? "Add external agent")}
          </SheetTitle>
          {agent ? <SheetDescription>Choose a name you recognize.</SheetDescription> : null}
        </SheetHeader>
        <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto overscroll-contain">
          {!agent ? (
            <FieldGroup className="shrink-0 px-4">
              <Controller
                name="kind"
                control={form.control}
                render={({ field, fieldState }) => (
                  <Field data-invalid={fieldState.invalid}>
                    <FieldLabel htmlFor="external-agent-kind" required>
                      Agent
                    </FieldLabel>
                    <Select
                      value={field.value}
                      onValueChange={field.onChange}
                      disabled={pending || environment !== undefined}
                    >
                      <SelectTrigger
                        id="external-agent-kind"
                        aria-invalid={fieldState.invalid}
                        className="w-full"
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {kinds.map((value) => (
                            <SelectItem
                              key={value}
                              value={value}
                              disabled={
                                value === "microsoft-copilot-studio" && !canManageCopilotStudio
                              }
                            >
                              <LensSourceIcon kind={value} />
                              {agentKinds[value]}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                    <FieldError errors={[fieldState.error]} />
                  </Field>
                )}
              />
            </FieldGroup>
          ) : null}
          {studio ? (
            <div className="shrink-0 px-4 pb-4">
              {canManageCopilotStudio ? (
                <CopilotStudio
                  workspaceId={workspace.id}
                  orgSlug={orgSlug}
                  workspaceSlug={workspaceSlug}
                  integrationId={environment?.id}
                  pending={pending}
                  startTransition={startTransition}
                  onSaved={(saved) => {
                    if (!environment) {
                      setCreatedConnection(saved)
                      return
                    }
                    onClose()
                  }}
                />
              ) : (
                <AdministrationState kind="forbidden" />
              )}
            </div>
          ) : (
            <form
              className="flex flex-1 flex-col"
              onSubmit={form.handleSubmit((input) =>
                startTransition(async () => {
                  if (agent) {
                    const result = await changeExternalAgentAction(
                      orgSlug,
                      workspaceSlug,
                      agent.clientId,
                      "rename",
                      input.name
                    )
                    if ("error" in result) {
                      form.setError("root", { message: result.error })
                      return
                    }
                    toast.success("Agent renamed")
                    onSaved(agent.clientId)
                    return
                  }
                  const result = await createExternalAgentAction(orgSlug, workspaceSlug, input)
                  if ("error" in result) {
                    form.setError("root", { message: result.error })
                    return
                  }
                  toast.success("Agent added")
                  onSaved(result.clientId)
                })
              )}
            >
              <FieldGroup className="px-4 pb-4">
                <Field data-invalid={!!form.formState.errors.name}>
                  <FieldLabel htmlFor="external-agent-name">Name</FieldLabel>
                  <Input
                    id="external-agent-name"
                    placeholder="e.g. Work laptop"
                    autoComplete="off"
                    maxLength={100}
                    disabled={pending}
                    aria-invalid={!!form.formState.errors.name}
                    {...form.register("name")}
                  />
                  <FieldError errors={[form.formState.errors.name]} />
                </Field>
                {form.formState.errors.root ? (
                  <Alert variant="destructive">
                    <CircleAlert aria-hidden="true" />
                    <AlertDescription>{form.formState.errors.root.message}</AlertDescription>
                  </Alert>
                ) : null}
              </FieldGroup>
              <SheetFooter>
                <LoadingButton pending={pending} type="submit">
                  {agent ? "Save" : "Add agent"}
                </LoadingButton>
              </SheetFooter>
            </form>
          )}
        </div>
      </SheetContent>
    </Sheet>
  )
}

function AgentSetup({ agent }: { agent: ExternalAgent }) {
  const unsupported = useUnsupported("Delegations")
  const [os, setOS] = useState("linux")
  if (agent.kind === "microsoft-copilot-studio")
    return (
      <FieldGroup className="p-4 pt-0">
        <Field>
          <FieldLabel>
            <Fingerprint aria-hidden className="size-4 text-muted-foreground" />
            Agent ID
          </FieldLabel>
          <div className="flex items-center gap-2">
            <Input
              readOnly
              value={agent.copilotStudioAgentId ?? ""}
              aria-label="Agent ID to copy"
            />
            <CopyButton content={agent.copilotStudioAgentId ?? ""} label="Copy agent ID" />
          </div>
        </Field>
        <FieldGroup className="grid grid-cols-2">
          <Field>
            <FieldLabel>
              <Activity aria-hidden className="size-4 text-muted-foreground" />
              Last active
            </FieldLabel>
            <FieldDescription>
              {agent.lastActiveAt ? (
                <RelativeDateTime value={agent.lastActiveAt} />
              ) : (
                "No activity yet"
              )}
            </FieldDescription>
          </Field>
          <Field>
            <FieldLabel>
              <CalendarDays aria-hidden className="size-4 text-muted-foreground" />
              Added
            </FieldLabel>
            <FieldDescription>
              <RelativeDateTime value={agent.createdAt} />
            </FieldDescription>
          </Field>
        </FieldGroup>
      </FieldGroup>
    )
  const config = `externalAgents:
  - ${JSON.stringify(agent.name)}:
      provider: ${agent.kind}
      serverUrl: ${window.location.origin}
      clientID: ${agent.clientId}
`
  const profile = `'${agent.name.replaceAll("'", os === "windows" ? "''" : "'\\''")}'`
  const provider = agent.kind === "github-copilot-cli" ? "copilot" : agent.kind
  const launch = `agentz launch ${provider} --profile ${profile} --`
  const login = `agentz login ${provider} --profile ${profile}`
  const version = {
    claude: "Claude Code 2.1.299+",
    codex: "Codex 0.162.1+",
    "github-copilot-cli": "GitHub Copilot CLI 1.0.106+",
    "github-copilot-desktop": "GitHub Copilot Desktop 1.1.35+ and a GitHub account",
    "chatgpt-desktop": "ChatGPT Desktop with Codex mode, plus Codex CLI 0.162.1+",
    "claude-desktop": "Claude Desktop with third-party inference configuration",
  }[agent.kind]
  const desktop =
    agent.kind === "chatgpt-desktop" ||
    agent.kind === "claude-desktop" ||
    agent.kind === "github-copilot-desktop"
  const separateLogin = desktop || agent.kind === "github-copilot-cli"
  const reconnect = agent.previouslyConnected && !agent.connected
  let modelInstructions = "Sign in and choose models. Skip this step if you only need MCP."
  if (agent.kind === "claude")
    modelInstructions = "Run /login in Claude Code to choose models. Skip if you only need MCP."
  if (agent.kind === "github-copilot-cli")
    modelInstructions = "Copilot conversations require a model grant. MCP access is separate."
  if (desktop)
    modelInstructions =
      "Sign in and choose models for desktop conversations. MCP access is separate."
  return (
    <FieldGroup className="p-4 pt-0">
      {unsupported ? (
        <Alert variant="info">
          <Info aria-hidden="true" />
          <AlertTitle>Models and MCP servers are unavailable to this agent</AlertTitle>
          <AlertDescription>{unsupported}</AlertDescription>
        </Alert>
      ) : null}
      {!agent.own ? (
        <Alert variant="info">
          <Info aria-hidden="true" />
          <AlertDescription>
            This agent belongs to {agent.user.name}. Its owner must complete login.
          </AlertDescription>
        </Alert>
      ) : null}
      <Field>
        <FieldLabel>1. Install the CLI</FieldLabel>
        <FieldDescription>Requires {version}</FieldDescription>
        <Button variant="outline" asChild className="w-fit">
          <a
            href="https://github.com/accuknox/agentz/releases/latest"
            target="_blank"
            rel="noreferrer"
          >
            Download AgentZ CLI
            <ArrowUpRight aria-hidden="true" data-icon="inline-end" />
          </a>
        </Button>
      </Field>
      <Field>
        <FieldLabel>2. Save your configuration</FieldLabel>
        <Tabs value={os} onValueChange={setOS}>
          <TabsList>
            <TabsTrigger value="linux">Linux</TabsTrigger>
            <TabsTrigger value="macos">macOS</TabsTrigger>
            <TabsTrigger value="windows">Windows</TabsTrigger>
          </TabsList>
          <TabsContent value="linux">
            <FieldDescription>
              <code>$XDG_CONFIG_HOME/agentz/config.yaml</code> or{" "}
              <code>~/.config/agentz/config.yaml</code>
            </FieldDescription>
          </TabsContent>
          <TabsContent value="macos">
            <FieldDescription>
              <code>~/Library/Application Support/agentz/config.yaml</code>
            </FieldDescription>
          </TabsContent>
          <TabsContent value="windows">
            <FieldDescription>
              <code>%APPDATA%\agentz\config.yaml</code>. Use PowerShell for the commands below.
            </FieldDescription>
          </TabsContent>
        </Tabs>
        <SetupCommand command={config} label="Copy configuration" />
        <FieldDescription>
          Add this entry to <code>externalAgents</code>. Keep your existing profiles.
        </FieldDescription>
      </Field>
      <Field>
        <FieldLabel>{reconnect ? "3. Reconnect models" : "3. Connect models"}</FieldLabel>
        {reconnect && agent.kind === "claude" ? (
          <SetupCommand command={`${launch} auth logout`} label="Copy logout command" />
        ) : null}
        <SetupCommand
          command={separateLogin || (reconnect && agent.kind === "codex") ? login : launch}
          label="Copy model connection command"
        />
        <FieldDescription>{modelInstructions}</FieldDescription>
      </Field>
      <Field>
        <FieldLabel>4. Connect MCP tools</FieldLabel>
        {agent.kind === "claude" ? (
          <SetupCommand
            command={`${launch} mcp add --transport http --scope user --client-id ${agent.clientId} --callback-port 8765 agentz ${window.location.origin}/api/mcp`}
            label="Copy MCP registration command"
          />
        ) : null}
        <SetupCommand
          command={separateLogin ? `${login} --mcp` : `${launch} mcp login agentz`}
          label="Copy MCP login command"
        />
        <FieldDescription>Choose tools, prompts and resources in the browser</FieldDescription>
      </Field>
      <Field>
        <FieldLabel>5. Launch {agentKinds[agent.kind]}</FieldLabel>
        <SetupCommand
          command={`agentz launch ${provider} --profile ${profile}`}
          label="Copy launch command"
        />
        {agent.kind === "claude-desktop" ? (
          <>
            <FieldDescription>Quit Claude Desktop before running this command.</FieldDescription>
            <FieldDescription>
              Use <code>desktop-connection.json</code> at the path printed in the terminal.
            </FieldDescription>
            <ol className="flex list-decimal flex-col gap-2 pl-5 text-sm text-muted-foreground">
              <li>Open Help &gt; Troubleshooting &gt; Enable Developer Mode.</li>
              <li>Open Developer &gt; Configure Third-Party Inference.</li>
              <li>Import the setup file and confirm its name.</li>
              <li>Click Apply Changes.</li>
            </ol>
          </>
        ) : null}
        {agent.kind === "github-copilot-desktop" ? (
          <>
            <FieldDescription>
              Quit GitHub Copilot Desktop before running this command.
            </FieldDescription>
            <FieldDescription>
              Open <code>desktop-connection.json</code> at the path printed in the terminal. Add its
              settings manually in the app.
            </FieldDescription>
            <ol className="flex list-decimal flex-col gap-2 pl-5 text-sm text-muted-foreground">
              <li>Sign in to GitHub.</li>
              <li>Open Settings &gt; Model providers.</li>
              <li>
                Add each provider in the file. Choose Custom endpoint for <code>openai</code> or
                Anthropic for <code>anthropic</code>.
              </li>
              <li>
                Copy <code>baseUrl</code> and <code>apiKey</code> into the matching fields. For
                Custom endpoint, choose the API format shown in <code>wireApi</code>.
              </li>
              <li>
                Add each model. Copy <code>id</code> into Model ID and <code>name</code> into
                Display name.
              </li>
              <li>Select an AgentZ model and start a local chat.</li>
            </ol>
          </>
        ) : null}
      </Field>
    </FieldGroup>
  )
}
