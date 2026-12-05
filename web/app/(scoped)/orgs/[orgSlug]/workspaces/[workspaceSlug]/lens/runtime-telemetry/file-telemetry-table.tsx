"use client"

import type { FileTelemetryActionData, FileTelemetryRow } from "@/data/types"
import {
  OutcomeSummary,
  outcomeColumns,
  RuntimeTelemetryTable,
  TruncateCell,
  type TelemetryTableColumn,
} from "@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/runtime-telemetry/telemetry-table"

const columns: TelemetryTableColumn<FileTelemetryRow>[] = [
  {
    key: "filePath",
    header: "File path accessed",
    layout: { minWidth: 224, contentMaxWidth: 448 },
    render: (row) => (
      <div className="flex min-w-0 flex-col">
        <TruncateCell value={row.filePath} />
        <OutcomeSummary row={row} />
      </div>
    ),
  },
  {
    key: "process",
    header: "Process",
    layout: { minWidth: 288, contentMaxWidth: 448, hiddenBelow: "@2xl" },
    render: (row) => <TruncateCell value={row.process} />,
  },
  ...outcomeColumns,
]

export function FileTelemetryTable({ data }: { data?: FileTelemetryActionData }) {
  return <RuntimeTelemetryTable columns={columns} data={data} emptyText="No file events found" />
}
