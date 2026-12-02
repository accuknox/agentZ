"use client"

import type { NetworkTelemetryActionData, NetworkTelemetryRow } from "@/data/types"
import {
  OutcomeSummary,
  outcomeColumns,
  RuntimeTelemetryTable,
  type TelemetryTableColumn,
} from "@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/runtime-telemetry/telemetry-table"

const columns: TelemetryTableColumn<NetworkTelemetryRow>[] = [
  {
    key: "destinationDomain",
    header: "Destination domain",
    layout: { minWidth: 208, contentMaxWidth: 320 },
    render: (row) => (
      <div className="flex min-w-0 flex-col">
        <span className="font-mono text-xs">{row.destinationDomain}</span>
        <OutcomeSummary row={row} />
      </div>
    ),
  },
  {
    key: "destinationIP",
    header: "Destination IP",
    layout: { minWidth: 160, width: 160, hiddenBelow: "@5xl" },
    render: (row) => <span className="font-mono text-xs">{row.destinationIP}</span>,
  },
  {
    key: "destinationPort",
    header: "Destination port",
    layout: { minWidth: 128, width: 128, hiddenBelow: "@6xl" },
    render: (row) => <span className="font-mono text-xs">{row.destinationPort}</span>,
  },
  {
    key: "protocol",
    header: "Protocol",
    layout: { minWidth: 128, width: 128, hiddenBelow: "@6xl" },
    render: (row) => <span className="font-mono text-xs">{row.protocol}</span>,
  },
  ...outcomeColumns,
]

export function NetworkTelemetryTable({ data }: { data?: NetworkTelemetryActionData }) {
  return <RuntimeTelemetryTable columns={columns} data={data} emptyText="No network events found" />
}
