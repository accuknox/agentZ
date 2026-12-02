"use client"

import type { ProcessTelemetryActionData, ProcessTelemetryRow } from "@/data/types"
import {
  OutcomeSummary,
  outcomeColumns,
  RuntimeTelemetryTable,
  TruncateCell,
  type TelemetryTableColumn,
} from "@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/runtime-telemetry/telemetry-table"

const columns: TelemetryTableColumn<ProcessTelemetryRow>[] = [
  {
    key: "process",
    header: "Process",
    layout: { minWidth: 144, contentMaxWidth: 256 },
    render: (row) => (
      <div className="flex min-w-0 flex-col">
        <TruncateCell value={row.process} />
        <OutcomeSummary row={row} />
      </div>
    ),
  },
  {
    key: "command",
    header: "Command",
    layout: { minWidth: 320, contentMaxWidth: 448, hiddenBelow: "@xl" },
    render: (row) => <TruncateCell value={row.command} />,
  },
  ...outcomeColumns,
]

export function ProcessTelemetryTable({ data }: { data?: ProcessTelemetryActionData }) {
  return <RuntimeTelemetryTable columns={columns} data={data} emptyText="No process events found" />
}
