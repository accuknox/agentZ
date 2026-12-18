"use client"

import { useState, useTransition } from "react"
import { useForm } from "react-hook-form"
import { zodResolver } from "@hookform/resolvers/zod"
import { Braces, CircleAlert, KeyRound, Webhook } from "lucide-react"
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
import type { Agent } from "@/lib/gateway/client"
import {
  createAPIKeyFormSchema,
  targetKey,
  type CreateAPIKeyFormValues,
} from "@/lib/validation/api-key"
import { createAPIKeyFormAction } from "./actions"
import { APIKeyMark } from "./api-key-table"
import { APIKeysSection } from "./api-keys-section"
import { CopyField, CreateKeyFields, NewSecret } from "./fields"
import { targetOption, WorkflowLabel, type AgentAppearances } from "./targets"

type Workflow = CreateAPIKeyFormValues["workflows"][number]

function webhookURL(origin: string, workflow: Workflow) {
  return `${origin}/api/workflow/${encodeURIComponent(workflow.agentName)}/${encodeURIComponent(workflow.workflowName)}/webhook`
}

function curl(url: string, placeholder: string) {
  return `curl -X POST \\
  "${url}" \\
  -H "X-API-Key: ${placeholder}" \\
  -H "Content-Type: application/json" \\
  -d '{}'`
}

export function WorkflowWebhookKeys({
  workspaceId,
  current,
  example,
  workflows,
  agents,
  keys,
  origin,
}: {
  workspaceId: string
  current: Workflow
  example?: string
  workflows: Workflow[]
  agents: Pick<Agent, "name" | "appearance">[]
  keys: APIKeyRow[]
  origin: string
}) {
  const appearances = new Map(agents.map((agent) => [agent.name, agent.appearance]))
  const options = workflows.map((workflow) => targetOption(workflow, appearances))
  const endpoint = webhookURL(origin, current)
  return (
    <APIKeysSection
      kind="webhook"
      workspaceId={workspaceId}
      keys={keys}
      appearances={appearances}
      options={options}
      emptyDescription="Create a key to let another system start this workflow."
      setup={
        <Field>
          <FieldLabel>Trigger a run</FieldLabel>
          <SetupCommand command={curl(endpoint, "$AGENTZ_WEBHOOK_KEY")} label="Copy cURL command" />
        </Field>
      }
      renderCreate={(onClose) => (
        <CreateWebhookKeySheet
          workspaceId={workspaceId}
          current={current}
          origin={origin}
          options={options}
          appearances={appearances}
          onClose={onClose}
        />
      )}
    >
      <FieldGroup className="max-w-2xl">
        <CopyField id="webhook-endpoint" label="Endpoint" value={endpoint} icon={Webhook} />
        <Field className="[&_pre]:max-h-40">
          <FieldLabel>
            <Braces aria-hidden className="size-4 text-muted-foreground" />
            Example JSON body
          </FieldLabel>
          {example ? (
            <SetupCommand command={example} label="Copy example JSON body" />
          ) : (
            <FieldDescription>Could not load workflow inputs.</FieldDescription>
          )}
        </Field>
      </FieldGroup>
    </APIKeysSection>
  )
}

function CreateWebhookKeySheet({
  workspaceId,
  current,
  origin,
  options,
  appearances,
  onClose,
}: {
  workspaceId: string
  current: Workflow
  origin: string
  options: MultiSelectDropdownOption[]
  appearances: AgentAppearances
  onClose: () => void
}) {
  const [created, setCreated] = useState<{ secret: string; workflows: Workflow[] }>()
  const [pending, startTransition] = useTransition()
  const form = useForm<CreateAPIKeyFormValues>({
    resolver: zodResolver(createAPIKeyFormSchema),
    defaultValues: {
      type: "webhook",
      name: "",
      expiresInDays: "none",
      agentNames: [],
      workflows: [current],
    },
  })
  const create = form.handleSubmit((values) =>
    startTransition(async () => {
      const result = await createAPIKeyFormAction({ workspaceId }, values)
      if (!result.key) {
        form.setError("root", { message: result.error?.message })
        return
      }
      setCreated({ secret: result.key.secret, workflows: values.workflows })
    })
  )
  return (
    <Sheet open onOpenChange={(open) => !open && !pending && onClose()}>
      <SheetContent size="md">
        <SheetHeader>
          <SheetTitle className="flex items-center gap-3">
            <APIKeyMark kind="webhook" />
            {created ? "Copy your key" : "New webhook key"}
          </SheetTitle>
          <SheetDescription>
            {created
              ? "Store this key in your CI or integration secrets."
              : "Let an external system start the workflows you choose."}
          </SheetDescription>
        </SheetHeader>
        {created ? (
          <>
            <SheetBody>
              <FieldGroup>
                <NewSecret secret={created.secret} />
                <WebhookSnippets
                  workflows={created.workflows}
                  current={current}
                  appearances={appearances}
                  origin={origin}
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
          <form className="flex min-h-0 flex-1 flex-col" onSubmit={create} noValidate>
            <SheetBody>
              <FieldGroup>
                <CreateKeyFields
                  control={form.control}
                  options={options}
                  placeholder="e.g. Support ticket alerts"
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

function WebhookSnippets({
  workflows,
  current,
  origin,
  appearances,
}: {
  workflows: Workflow[]
  current: Workflow
  origin: string
  appearances: AgentAppearances
}) {
  const [selected, setSelected] = useState(targetKey(current))
  const workflow = workflows.find((item) => targetKey(item) === selected) ?? workflows[0]
  if (!workflow) return null
  const url = webhookURL(origin, workflow)
  const commands = {
    cURL: curl(url, "YOUR_API_KEY"),
    JavaScript: `await fetch(
  "${url}",
  {
    method: "POST",
    headers: {
      "X-API-Key": "YOUR_API_KEY",
      "Content-Type": "application/json",
    },
    body: JSON.stringify({}),
  }
)`,
    Python: `import requests

requests.post(
    "${url}",
    headers={"X-API-Key": "YOUR_API_KEY"},
    json={},
)`,
  }
  return (
    <Field>
      <FieldLabel>Trigger a run</FieldLabel>
      {workflows.length > 1 ? (
        <Select value={targetKey(workflow)} onValueChange={setSelected}>
          <SelectTrigger aria-label="Workflow" className="w-full">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectGroup>
              {workflows.map((item) => (
                <SelectItem key={targetKey(item)} value={targetKey(item)}>
                  <WorkflowLabel target={item} appearances={appearances} />
                </SelectItem>
              ))}
            </SelectGroup>
          </SelectContent>
        </Select>
      ) : null}
      <Tabs defaultValue="cURL">
        <TabsList>
          {Object.keys(commands).map((language) => (
            <TabsTrigger key={language} value={language}>
              {language}
            </TabsTrigger>
          ))}
        </TabsList>
        {Object.entries(commands).map(([language, command]) => (
          <TabsContent key={language} value={language}>
            <SetupCommand command={command} label={`Copy ${language} snippet`} />
          </TabsContent>
        ))}
      </Tabs>
      <FieldDescription>
        Replace the empty JSON object with your workflow’s inputs.
      </FieldDescription>
    </Field>
  )
}
