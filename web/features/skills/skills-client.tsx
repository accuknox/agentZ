"use client"

import { AgentAvatar } from "@/components/interior/agent-presence"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"

import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import { useRouter } from "@bprogress/next/app"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import {
  Download,
  History,
  Lock,
  MoreHorizontal,
  Pencil,
  ScrollText,
  Trash2,
  TriangleAlert,
  Upload,
  CircleAlert,
} from "lucide-react"
import { usePathname, useSearchParams } from "next/navigation"
import dynamic from "next/dynamic"
import {
  agentReadiness,
  useWakeAgent,
  useWakeWhenOpened,
  watchAgentsQueryOptions,
  AgentStatusGlyph,
  WakeButton,
} from "@/components/agent-readiness"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  AdministrationState,
  type AdministrationPageScope,
} from "@/components/administration"
import { Button } from "@/components/ui/button"
import { Alert, AlertDescription } from "@/components/ui/alert"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { DisabledReason } from "@/components/ui/tooltip"
import {
  deleteImmutableSkills,
  deleteAgentMutableSkills,
  exportAgentMutableSkills,
  exportImmutableSkills,
  updateSkill,
  type Agent,
  type ImmutableSkillSummary,
  type MutableSkillSortByQuery,
  type MutableSkillSummary,
  type SkillSummarySortByQuery,
  type SortOrderQuery,
} from "@/lib/gateway/client"
import {
  listAgentMutableSkillsOptions,
  listImmutableSkillSummariesOptions,
  listImmutableSkillVersionsOptions,
} from "@/lib/gateway/client/@tanstack/react-query.gen"

import { SkillTable } from "./skill-table"
import { resourceLabels } from "@/lib/resource-labels"

const pageSize = 50
const allAgentsValue = "__all_agents__"
const SkillImportDialog = dynamic(() =>
  import("./skill-import-dialog").then((m) => m.SkillImportDialog)
)
type SkillKind = "mutable" | "immutable"
const mutableSorts = ["name", "file_count", "size_bytes", "modified_at"] as const
type MutableSkill = MutableSkillSummary & { key: string; type: "mutable" }
export type ImmutableSkill = ImmutableSkillSummary & { key: string; type: "immutable" }
export type Skill = MutableSkill | ImmutableSkill

type SkillListData = {
  skills: Skill[]
  nextPageToken: string
  hasNextPage: boolean
}

const emptySkills: Skill[] = []

type SkillsClientProps = {
  agents: Agent[]
  canCreateImmutable: boolean
  canReadImmutable: boolean
  pageScope: AdministrationPageScope
  workspaceId?: string
}

export function SkillsClient(props: SkillsClientProps) {
  const search = useSearchParams()
  // Browser navigation must also clear selections and dialogs from the old scope.
  const key = JSON.stringify([props.workspaceId, search.get("type"), search.get("agent_name")])
  return <Skills key={key} {...props} />
}

const noop = () => {}

/** SkillsSkeleton holds the page while its scope resolves; Workspaces open on an Agent's mutable skills. */
export function SkillsSkeleton({ workspace }: { workspace: boolean }) {
  const search = useSearchParams()
  const immutable = !workspace || search.get("type") === "immutable"
  return (
    <>
      <AdministrationPageHeaderSkeleton
        actions={
          <div className="flex items-center gap-2">
            <Button disabled>
              <Upload />
              {resourceLabels.skill.action}
            </Button>
            <Button disabled size="icon" variant="ghost">
              <span className="sr-only">Open skills menu</span>
              <MoreHorizontal />
            </Button>
          </div>
        }
        scope
        title={resourceLabels.skill.collection}
      />
      <div className="flex min-h-14 flex-col gap-3 bg-background px-4 py-2 sm:flex-row sm:items-center sm:justify-between sm:px-6">
        <div className="grid w-full gap-2 sm:flex sm:w-auto sm:items-center">
          {workspace ? <Skeleton className="h-8 w-full rounded-md sm:w-40" /> : null}
          <Skeleton className="h-8 w-full rounded-md sm:w-64 sm:min-w-52" />
        </div>
      </div>
      <SkillTable
        data={emptySkills}
        disabled={false}
        error={null}
        exporting={false}
        hasNextPage={false}
        loading
        nextPageToken=""
        selected={new Set()}
        setSelected={noop}
        showAgents={immutable && !search.get("agent_name")}
        showImmutable={immutable}
        showOrganization={workspace}
        sortBy="name"
        sortOrder="asc"
        onDelete={noop}
        onEdit={noop}
        onExport={noop}
      />
    </>
  )
}

function Skills({
  agents,
  canCreateImmutable,
  canReadImmutable,
  pageScope,
  workspaceId,
}: SkillsClientProps) {
  const router = useRouter()
  const pathname = usePathname()
  const searchParams = useSearchParams()
  const queryClient = useQueryClient()
  const agentsQuery = useQuery({
    ...watchAgentsQueryOptions(workspaceId ?? "", agents),
    enabled: workspaceId !== undefined,
  })
  const liveAgents = agentsQuery.data ?? agents
  const firstAgentName = liveAgents[0]?.name ?? ""
  const canUseMutable = workspaceId !== undefined && liveAgents.length > 0
  const kind = searchParams.get("type")
  const requestedKind = kind === "mutable" || kind === "immutable" ? kind : undefined
  const startType: SkillKind =
    canUseMutable && !(requestedKind === "immutable" && canReadImmutable) ? "mutable" : "immutable"
  const requestedAgent = liveAgents.find(
    (agent) => agent.name === searchParams.get("agent_name")
  )?.name
  const startAgentName =
    requestedAgent ?? (startType === "immutable" ? allAgentsValue : firstAgentName)
  const [type, setType] = React.useState<SkillKind>(startType)
  const [agentName, setAgentName] = React.useState(startAgentName)
  const [selected, setSelected] = React.useState<Set<string>>(() => new Set())
  const [error, setError] = React.useState<string>()
  const [deleteKeys, setDeleteKeys] = React.useState<string[]>([])
  const [editingSkill, setEditingSkill] = React.useState<ImmutableSkill>()
  const [importOpen, setImportOpen] = React.useState(false)
  const [exporting, setExporting] = React.useState(false)
  const scopeHeaders = workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined
  const routeType = requestedKind ?? startType
  const routeAgentName = searchParams.get("agent_name") ?? ""
  const requestedSort = searchParams.get("sort_by")
  const mutableSortBy: MutableSkillSortByQuery =
    mutableSorts.find((key) => key === requestedSort) ?? "name"
  const immutableSortBy: SkillSummarySortByQuery =
    requestedSort === "version" ? "version" : mutableSortBy
  const sortBy = type === "mutable" ? mutableSortBy : immutableSortBy
  const sortOrder: SortOrderQuery = searchParams.get("sort_order") === "desc" ? "desc" : "asc"
  const pageToken =
    routeType === type && (routeAgentName === "" || routeAgentName === agentName)
      ? (searchParams.get("page_token") ?? "")
      : ""
  const selectedAgent = liveAgents.find((agent) => agent.name === agentName)
  const readiness = agentReadiness(selectedAgent)
  const ready = type === "immutable" || readiness.kind === "idle"
  const { wake, pending: wakePending } = useWakeAgent(workspaceId ?? "", agentName)
  // Picking an Agent routes here with it named, so this also wakes a picked Agent.
  useWakeWhenOpened(readiness, wake, startType === "mutable" && requestedAgent !== undefined)
  let waitingText = `Waking ${agentName}...`
  if (readiness.kind === "asleep")
    waitingText = `${agentName} is asleep. Its skills show once it's awake.`
  if (readiness.kind === "failed") waitingText = `${agentName} couldn't wake up.`
  const waiting = (
    <span className="flex flex-col items-center gap-3">
      <span className="flex items-center gap-2">
        <span aria-hidden="true">
          <AgentStatusGlyph readiness={readiness} />
        </span>
        {waitingText}
      </span>
      {readiness.kind === "asleep" || readiness.kind === "failed" ? (
        <WakeButton
          pending={wakePending}
          onClick={wake}
          agentName={readiness.kind === "asleep" ? agentName : undefined}
        />
      ) : null}
    </span>
  )
  const mutableOptions = listAgentMutableSkillsOptions({
    headers: scopeHeaders,
    path: { agentName },
    query: {
      limit: pageSize,
      page_token: pageToken || undefined,
      sort_by: mutableSortBy,
      sort_order: sortOrder,
    },
  })
  const immutableOptions = listImmutableSkillSummariesOptions({
    headers: scopeHeaders,
    query: {
      agent_name: agentName === allAgentsValue ? undefined : agentName,
      limit: pageSize,
      page_token: pageToken || undefined,
      sort_by: immutableSortBy,
      sort_order: sortOrder,
    },
  })
  const mutableQuery = useQuery({
    ...mutableOptions,
    enabled: type === "mutable" && agentName.length > 0 && ready,
    select: (result): SkillListData => ({
      skills: result.skills.map((skill) => ({
        ...skill,
        key: skill.name,
        type: "mutable",
      })),
      nextPageToken: result.next_page_token,
      hasNextPage: result.next_page_token.length > 0,
    }),
  })
  const immutableQuery = useQuery({
    ...immutableOptions,
    enabled: type === "immutable" && canReadImmutable,
    select: (result): SkillListData => ({
      skills: result.skills.map((skill) => ({
        ...skill,
        key: `${skill.scope}/${skill.name}`,
        type: "immutable",
      })),
      nextPageToken: result.next_page_token,
      hasNextPage: result.next_page_token.length > 0,
    }),
  })
  const query = type === "mutable" ? mutableQuery : immutableQuery
  const queryKey = type === "mutable" ? mutableOptions.queryKey : immutableOptions.queryKey
  const skills = query.data?.skills ?? emptySkills
  const skillsByKey = React.useMemo(
    () => new Map(skills.map((skill) => [skill.key, skill])),
    [skills]
  )
  const activeSelected = React.useMemo(
    () => new Set([...selected].filter((key) => skillsByKey.has(key))),
    [selected, skillsByKey]
  )
  const deleteTargets = deleteKeys.flatMap((key) => {
    const skill = skillsByKey.get(key)
    return skill ? [skill] : []
  })
  const canDeleteSelected =
    activeSelected.size > 0 &&
    [...activeSelected].every((key) => {
      const skill = skillsByKey.get(key)
      return skill?.type === "mutable" || skill?.can_delete === true
    })

  function routeFor(nextType: SkillKind, nextAgentName: string) {
    const params = new URLSearchParams(searchParams)
    params.set("type", nextType)
    if (nextAgentName && (nextType === "mutable" || nextAgentName !== allAgentsValue)) {
      params.set("agent_name", nextAgentName)
    } else {
      params.delete("agent_name")
    }
    params.delete("page_token")
    params.delete("token_stack")
    params.delete("sort_by")
    params.delete("sort_order")
    return `${pathname}?${params}`
  }

  function chooseType(nextType: SkillKind) {
    let nextAgentName = agentName && agentName !== allAgentsValue ? agentName : firstAgentName
    if (nextType === "immutable") nextAgentName = agentName || allAgentsValue
    setSelected(new Set())
    setType(nextType)
    setAgentName(nextAgentName)
    router.replace(routeFor(nextType, nextAgentName))
  }

  function chooseAgent(nextAgentName: string) {
    setSelected(new Set())
    setAgentName(nextAgentName)
    router.replace(routeFor(type, nextAgentName))
  }

  async function refreshSkills() {
    await queryClient.invalidateQueries({ queryKey })
  }

  async function exportSkills(keys: string[]) {
    const targets = keys.flatMap((key) => {
      const skill = skillsByKey.get(key)
      return skill ? [skill] : []
    })
    const first = targets[0]
    if (!first || exporting) {
      return
    }
    const request =
      type === "mutable"
        ? selectedAgent
          ? exportAgentMutableSkills({
              body: { skill_names: targets.map((skill) => skill.name) },
              headers: scopeHeaders,
              path: { agentName: selectedAgent.name },
            })
          : undefined
        : exportImmutableSkills({
            body: {
              skills: targets.flatMap((skill) =>
                skill.type === "immutable" ? [{ name: skill.name, scope: skill.scope }] : []
              ),
            },
            headers: scopeHeaders,
          })
    if (!request) return
    setError(undefined)
    setExporting(true)
    try {
      const result = await request
      if (result.error) {
        setError(result.error.message)
        toast.error(targets.length === 1 ? "Failed to export skill" : "Failed to export skills")
        return
      }

      let filename = "skills.zip"
      if (type === "mutable" && selectedAgent) {
        filename =
          targets.length === 1
            ? `${selectedAgent.name}-${first.name}.zip`
            : `${selectedAgent.name}-skills.zip`
      }
      const href = URL.createObjectURL(result.data)
      const link = document.createElement("a")
      link.href = href
      link.download = filename
      link.click()
      URL.revokeObjectURL(href)
      toast.success(targets.length === 1 ? "Skill exported" : "Skills exported")
    } finally {
      setExporting(false)
    }
  }

  async function deleteSelected() {
    if (deleteTargets.length === 0) {
      return
    }
    setError(undefined)

    const namesToDelete = deleteTargets.map((skill) => skill.name)
    const request =
      type === "mutable"
        ? selectedAgent
          ? deleteAgentMutableSkills({
              body: { skill_names: namesToDelete },
              headers: scopeHeaders,
              path: { agentName: selectedAgent.name },
            })
          : undefined
        : deleteImmutableSkills({
            body: { skill_names: namesToDelete },
            headers: scopeHeaders,
          })
    if (!request) return
    const result = await request
    if (result.error) {
      setError(result.error.message)
      toast.error(result.error.message)
      await refreshSkills()
      return
    }
    setDeleteKeys([])
    setSelected(new Set())
    toast.success(namesToDelete.length === 1 ? "Skill deletion started" : "Skill deletions started")
    await refreshSkills()
  }

  const actionsEnabled = ready && (type === "immutable" || agentName.length > 0)
  const canImport = type === "mutable" ? ready : canCreateImmutable
  const showAgentFilter = type === "immutable" || liveAgents.length > 0

  return (
    <>
      <AdministrationPageHeader
        actions={
          <SkillsActions
            canDelete={canDeleteSelected}
            canImport={canImport}
            disabled={!actionsEnabled}
            exporting={exporting}
            hasSelection={activeSelected.size > 0}
            onDelete={() => setDeleteKeys([...activeSelected])}
            onExport={() => void exportSkills([...activeSelected])}
            onImport={() => setImportOpen(true)}
          />
        }
        scope={pageScope}
        title={resourceLabels.skill.collection}
      />
      <div className="flex min-h-14 flex-col gap-3 bg-background px-4 py-2 sm:flex-row sm:items-center sm:justify-between sm:px-6">
        <div className="grid w-full gap-2 sm:flex sm:w-auto sm:items-center">
          {workspaceId ? (
            <Select
              value={type}
              onValueChange={(value) => {
                if (value === "mutable" || value === "immutable") chooseType(value)
              }}
            >
              <SelectTrigger
                aria-label="Skill type"
                className="h-8 w-full min-w-0 rounded-md sm:w-40"
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {canUseMutable ? (
                    <SelectItem value="mutable">
                      <Pencil className="inline-block" />
                      Mutable
                    </SelectItem>
                  ) : null}
                  {canReadImmutable ? (
                    <SelectItem value="immutable">
                      <Lock className="inline-block" />
                      Immutable
                    </SelectItem>
                  ) : null}
                </SelectGroup>
              </SelectContent>
            </Select>
          ) : null}
          {showAgentFilter ? (
            <Select value={agentName} onValueChange={chooseAgent}>
              <SelectTrigger
                aria-label="Agent"
                className="h-8 w-full min-w-0 rounded-md sm:w-64 sm:min-w-52"
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {type === "immutable" ? (
                    <SelectItem value={allAgentsValue}>
                      <ScrollText className="inline-block" />
                      All
                    </SelectItem>
                  ) : null}
                  {liveAgents.map((agent) => (
                    <SelectItem key={agent.name} value={agent.name}>
                      <AgentAvatar appearance={agent.appearance} />
                      {agent.name}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
          ) : null}
        </div>
      </div>
      {error ? (
        <Alert className="my-4 px-4 md:px-6" variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      ) : null}
      {!query.isPending && !query.error && skills.length === 0 ? (
        <AdministrationState
          icon={ScrollText}
          kind={canImport ? "welcome" : "empty"}
          title="No skills"
          description="Import a Markdown file or ZIP bundle to give agents reusable instructions."
        />
      ) : (
        <SkillTable
          data={skills}
          disabled={!ready}
          waiting={waiting}
          error={query.error}
          exporting={exporting}
          hasNextPage={query.data?.hasNextPage ?? false}
          loading={query.isLoading}
          nextPageToken={query.data?.nextPageToken ?? ""}
          selected={activeSelected}
          showAgents={type === "immutable" && agentName === allAgentsValue}
          showImmutable={type === "immutable"}
          showOrganization={workspaceId !== undefined}
          setSelected={setSelected}
          sortBy={sortBy}
          sortOrder={sortOrder}
          onDelete={(key) => setDeleteKeys([key])}
          onEdit={setEditingSkill}
          onExport={(key) => void exportSkills([key])}
        />
      )}
      {importOpen && (
        <React.Suspense
          fallback={
            <Dialog open onOpenChange={setImportOpen}>
              <DialogContent className="sm:max-w-2xl">
                <DialogHeader>
                  <DialogTitle>Import skills</DialogTitle>
                  <DialogDescription asChild>
                    <Skeleton className="h-28 w-full sm:h-20" />
                  </DialogDescription>
                </DialogHeader>
                <div role="status" aria-label="Loading skill import" className="space-y-4">
                  <div className="flex min-h-36 w-full flex-col items-center justify-center gap-3 rounded-lg border-2 border-dashed border-muted-foreground/50 p-6">
                    <Skeleton className="size-7" />
                    <Skeleton className="h-5 w-48 max-w-full" />
                  </div>
                  <DialogFooter>
                    <Skeleton className="h-8 w-24" />
                  </DialogFooter>
                </div>
              </DialogContent>
            </Dialog>
          }
        >
          <SkillImportDialog
            agents={liveAgents}
            canImportImmutable={canCreateImmutable && canReadImmutable}
            open={importOpen}
            setOpen={setImportOpen}
            onImported={refreshSkills}
            workspaceId={workspaceId}
          />
        </React.Suspense>
      )}
      <EditSkillDialog
        key={editingSkill ? `${editingSkill.name}:${editingSkill.version}` : "edit-skill"}
        skill={editingSkill}
        open={editingSkill !== undefined}
        setOpen={(open) => {
          if (!open) {
            setEditingSkill(undefined)
          }
        }}
        onUpdated={refreshSkills}
        workspaceId={workspaceId}
      />
      <DeleteDialog
        open={deleteKeys.length > 0}
        targets={deleteTargets}
        setOpen={(open) => {
          if (!open) {
            setDeleteKeys([])
          }
        }}
        onDelete={deleteSelected}
      />
    </>
  )
}

function SkillsActions({
  canDelete,
  canImport,
  disabled,
  exporting,
  hasSelection,
  onDelete,
  onExport,
  onImport,
}: {
  canDelete: boolean
  canImport: boolean
  disabled: boolean
  exporting: boolean
  hasSelection: boolean
  onDelete: () => void
  onExport: () => void
  onImport: () => void
}) {
  const blocker = disabled
    ? "Wait for the agent to become ready before managing its skills."
    : !hasSelection
      ? "Select one or more skills to export or delete."
      : undefined
  const trigger = (
    <Button variant="ghost" size="icon" disabled={Boolean(blocker)}>
      <span className="sr-only">Open skills menu</span>
      <MoreHorizontal />
    </Button>
  )

  return (
    <div className="flex items-center gap-2">
      {canImport ? (
        <Button onClick={onImport}>
          <Upload />
          {resourceLabels.skill.action}
        </Button>
      ) : null}
      <DropdownMenu>
        {blocker ? (
          <DisabledReason reason={blocker}>{trigger}</DisabledReason>
        ) : (
          <DropdownMenuTrigger asChild>{trigger}</DropdownMenuTrigger>
        )}
        <DropdownMenuContent align="end">
          <DropdownMenuGroup>
            <DropdownMenuItem aria-busy={exporting} disabled={exporting} onSelect={onExport}>
              {exporting ? <Spinner /> : <Download />}
              {exporting ? "Exporting…" : "Export"}
            </DropdownMenuItem>
            <DropdownMenuItem variant="destructive" disabled={!canDelete} onSelect={onDelete}>
              <Trash2 />
              Delete
            </DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function EditSkillDialog({
  skill,
  open,
  setOpen,
  onUpdated,
  workspaceId,
}: {
  skill?: ImmutableSkill
  open: boolean
  setOpen: (open: boolean) => void
  onUpdated: () => Promise<void>
  workspaceId?: string
}) {
  const [error, setError] = React.useState<string>()
  const [pending, startTransition] = React.useTransition()
  const [version, setVersion] = React.useState(skill?.version)
  const scopeHeaders = workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined
  const versionsQuery = useQuery({
    ...listImmutableSkillVersionsOptions({
      headers: scopeHeaders,
      path: { skillName: skill?.name ?? "" },
      query: { scope: workspaceId ? "Workspace" : "Organisation" },
    }),
    enabled: open && skill !== undefined,
  })
  const versionValues = new Set(versionsQuery.data ?? [])
  if (skill) {
    versionValues.add(skill.version)
  }
  const versions = [...versionValues].toSorted((a, b) => a - b)
  const versionsByValue = new Map(versions.map((item) => [String(item), item]))

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!skill) {
      return
    }
    if (version === undefined || !versions.includes(version)) {
      setError("Version is unavailable")
      return
    }

    startTransition(async () => {
      setError(undefined)
      const result = await updateSkill({
        headers: scopeHeaders,
        path: { skillName: skill.name },
        body: { version },
      })
      if (result.error) {
        setError(result.error.message)
        toast.error("Failed to update skill version")
        return
      }
      toast.success("Skill version updated")
      setOpen(false)
      await onUpdated()
    })
  }

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{skill ? `Change version for ${skill.name}` : "Change version"}</DialogTitle>
        </DialogHeader>
        <form className="space-y-4" onSubmit={submit}>
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="skill-edit-version" required>
                Version
              </FieldLabel>
              <Select
                value={version === undefined ? "" : String(version)}
                disabled={pending || versionsQuery.isPending}
                onValueChange={(value) => {
                  setError(undefined)
                  setVersion(versionsByValue.get(value))
                }}
              >
                <SelectTrigger
                  id="skill-edit-version"
                  aria-invalid={error !== undefined}
                  aria-required="true"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    {versions.map((item) => (
                      <SelectItem key={item} value={String(item)}>
                        <History />v{item}
                      </SelectItem>
                    ))}
                  </SelectGroup>
                </SelectContent>
              </Select>
            </Field>
          </FieldGroup>
          {(error ?? versionsQuery.error?.message) ? (
            <Alert variant="destructive">
              <CircleAlert aria-hidden="true" />
              <AlertDescription>{error ?? versionsQuery.error?.message}</AlertDescription>
            </Alert>
          ) : null}
          <DialogFooter>
            <DialogClose asChild>
              <Button type="button" variant="outline" disabled={pending}>
                Cancel
              </Button>
            </DialogClose>
            <LoadingButton
              pending={pending}
              type="submit"
              disabled={pending || versions.length === 0}
            >
              <Pencil />
              Update
            </LoadingButton>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function DeleteDialog({
  open,
  targets,
  setOpen,
  onDelete,
}: {
  open: boolean
  targets: Skill[]
  setOpen: (open: boolean) => void
  onDelete: () => Promise<void>
}) {
  const [pending, startTransition] = React.useTransition()
  const names = targets.map((skill) => skill.name)
  const immutable = targets.filter((skill) => skill.type === "immutable")
  const agentRefs = new Set(immutable.flatMap((skill) => skill.agents))
  const sandboxRefs = new Set(immutable.flatMap((skill) => skill.sandboxes))
  const hasRefs = agentRefs.size > 0 || sandboxRefs.size > 0
  const title = names.length === 1 ? `Delete ${names[0]}?` : `Delete ${names.length} skills?`

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>This permanently deletes the selected skill.</DialogDescription>
        </DialogHeader>
        {hasRefs ? (
          <Alert variant="warning">
            <TriangleAlert aria-hidden="true" />
            <AlertDescription>
              Remove the selected skills from these consumers before deleting them.
              {agentRefs.size > 0 ? <p>Agents: {Array.from(agentRefs).join(", ")}</p> : null}
              {sandboxRefs.size > 0 ? <p>Sandboxes: {Array.from(sandboxRefs).join(", ")}</p> : null}
            </AlertDescription>
          </Alert>
        ) : null}
        <DialogFooter>
          <DialogClose asChild>
            <Button type="button" variant="outline" disabled={pending}>
              Cancel
            </Button>
          </DialogClose>
          <HoldToConfirm
            pending={pending}
            type="button"
            variant="destructive"
            disabled={pending || hasRefs}
            onConfirm={() => {
              startTransition(async () => {
                await onDelete()
              })
            }}
          >
            <Trash2 />
            Hold to delete
          </HoldToConfirm>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
