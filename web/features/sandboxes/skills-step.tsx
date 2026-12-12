import { browserCall } from "@/lib/gateway/call"
import {
  listSkills,
  type ImmutableSkillSortByQuery,
  type ResourceReference,
  type Skill,
} from "@/lib/gateway/client"
import { useSearchParams } from "next/navigation"
import { type ColumnDef, type SortingState, useTable } from "@tanstack/react-table"
import { zodResolver } from "@hookform/resolvers/zod"
import * as React from "react"
import { useForm, useWatch } from "react-hook-form"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
} from "@/components/admin-data-grid"
import { Badge } from "@/components/ui/badge"
import { Switch } from "@/components/ui/switch"
import * as z from "zod"
import { useServerSorting } from "@/lib/use-token-pagination"
import {
  skillsStepSchema,
  type SkillsStepValues,
  formIdByStep,
  StepNavigation,
} from "./wizard-form"
import { useCursorPage, SelectionPagination } from "./selection"

type SkillsStepProps = {
  immutableSkills: Skill[]
  initialNextPageToken: string
  initialSkills: ResourceReference[]
  workspaceId?: string
  onNext: (skills: ResourceReference[]) => void
}

const skillLayout: Record<string, AdminColumnLayout> = {
  name: { minWidth: 224, contentMaxWidth: 320 },
  version: { minWidth: 112, width: 112 },
  modified: { minWidth: 128, width: 128 },
  attach: { minWidth: 56, width: 56 },
}

function createSkillSelectionColumns({
  selectedReferences,
  onSelectedChange,
}: {
  selectedReferences: ReadonlySet<string>
  onSelectedChange: (skill: Skill, checked: boolean) => void
}): ColumnDef<AdminTableFeatures, Skill>[] {
  return [
    {
      accessorKey: "name",
      enableSorting: true,
      header: "Name",
      cell: ({ row }) => (
        <div className="flex min-w-0 items-center gap-2">
          <span className="block min-w-0 truncate font-medium" title={row.original.name}>
            {row.original.name}
          </span>
          <Badge variant="outline">{row.original.scope}</Badge>
        </div>
      ),
    },
    {
      id: "version",
      accessorKey: "version",
      enableSorting: true,
      header: "Version",
      cell: ({ row }) => `v${row.original.version}`,
    },
    {
      id: "attach",
      header: "",
      accessorFn: (row) => selectedReferences.has(JSON.stringify([row.scope, row.name])),
      cell: ({ row }) => {
        const skill = row.original
        const selected = selectedReferences.has(JSON.stringify([skill.scope, skill.name]))

        return (
          <div className="flex justify-end">
            <Switch
              checked={selected}
              aria-label={`Attach ${skill.name}`}
              onCheckedChange={(checked) => onSelectedChange(skill, checked)}
            />
          </div>
        )
      },
    },
  ]
}

export function SkillsStep({
  immutableSkills,
  initialNextPageToken,
  initialSkills,
  workspaceId,
  onNext,
}: SkillsStepProps) {
  const searchParams = useSearchParams()
  const requestedSortBy = z.enum(["name", "version"]).safeParse(searchParams.get("skill_sort_by"))
  const requestedSortOrder = z.enum(["asc", "desc"]).safeParse(searchParams.get("skill_sort_order"))
  const sortBy: ImmutableSkillSortByQuery = requestedSortBy.success ? requestedSortBy.data : "name"
  const sortOrder = requestedSortOrder.success ? requestedSortOrder.data : "asc"
  const sorting: SortingState = [{ id: sortBy, desc: sortOrder === "desc" }]
  const { onSortingChange } = useServerSorting({
    fields: { name: "name", version: "version" } satisfies Record<
      string,
      ImmutableSkillSortByQuery
    >,
    sortByKey: "skill_sort_by",
    sortOrderKey: "skill_sort_order",
    sorting,
  })
  const form = useForm<SkillsStepValues>({
    resolver: zodResolver(skillsStepSchema),
    defaultValues: {
      skills: initialSkills,
    },
  })
  const selected = useWatch({
    control: form.control,
    name: "skills",
    defaultValue: initialSkills,
  })
  const selectedReferences = React.useMemo(
    () => new Set(selected.map((ref) => JSON.stringify([ref.scope, ref.name]))),
    [selected]
  )

  const setSelected = React.useCallback(
    (skill: Skill, checked: boolean) => {
      const current = form.getValues("skills") ?? []
      const next = checked
        ? [...current, { scope: skill.scope, name: skill.name }].toSorted(
            (a, b) => a.name.localeCompare(b.name) || a.scope.localeCompare(b.scope)
          )
        : current.filter((ref) => ref.scope !== skill.scope || ref.name !== skill.name)

      form.setValue("skills", next, {
        shouldDirty: true,
        shouldValidate: true,
      })
    },
    [form]
  )

  const sort = `${sortBy}:${sortOrder}`
  const page = useCursorPage(
    "skills",
    workspaceId,
    sort,
    sort === "name:asc"
      ? { rows: immutableSkills, nextPageToken: initialNextPageToken }
      : undefined,
    async (signal, page_token) => {
      const { data, error } = await listSkills({
        ...browserCall(workspaceId, signal),
        query: { limit: 50, page_token, sort_by: sortBy, sort_order: sortOrder },
      })
      if (error) throw new globalThis.Error(error.message)
      return { rows: data.skills, nextPageToken: data.next_page_token }
    }
  )
  const columns = React.useMemo(
    () =>
      createSkillSelectionColumns({
        selectedReferences,
        onSelectedChange: setSelected,
      }),
    [selectedReferences, setSelected]
  )

  const table = useTable({
    data: page.rows,
    columns,
    features: adminTableFeatures,
    manualSorting: true,
    onSortingChange,
    state: { sorting },
  })

  return (
    <form
      id={formIdByStep.skills}
      onSubmit={form.handleSubmit((data) => onNext(data.skills.toSorted()))}
      className="flex min-h-full w-full min-w-0 flex-col gap-5"
      noValidate
    >
      <div className="-mx-4 w-[calc(100%+2rem)] min-w-0 space-y-4 sm:-mx-6 sm:w-[calc(100%+3rem)]">
        <AdminDataGrid
          ariaLabel="Skills"
          emptyState={<p className="py-8 text-center text-muted-foreground">No skills found.</p>}
          layout={skillLayout}
          pagination={<SelectionPagination page={page} />}
          rows={page.rows}
          table={table}
        />
      </div>
      <StepNavigation pending={form.formState.isSubmitting} />
    </form>
  )
}
