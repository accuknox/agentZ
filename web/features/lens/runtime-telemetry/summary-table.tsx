"use client"

import type {
  FileTelemetryRow,
  NetworkTelemetryRow,
  ProcessTelemetryRow,
  RuntimeTelemetryTab,
  TelemetrySummary,
} from "@/data/types"
import {
  OutcomeSummary,
  outcomeColumns,
  RuntimeTelemetryTable,
  TruncateCell,
  type TelemetryTableColumn,
} from "./telemetry-table"

const processColumns: TelemetryTableColumn<ProcessTelemetryRow>[] = [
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

const fileColumns: TelemetryTableColumn<FileTelemetryRow>[] = [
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

const networkColumns: TelemetryTableColumn<NetworkTelemetryRow>[] = [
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

/** Without data, the table holds the loading layout of its tab. */
export function TelemetrySummaryTable({
  tab,
  data,
}: {
  tab: RuntimeTelemetryTab
  data?: TelemetrySummary
}) {
  const emptyText = `No ${tab} events found`
  if (tab === "process")
    return (
      <RuntimeTelemetryTable
        columns={processColumns}
        data={data?.tab === "process" ? data : undefined}
        emptyText={emptyText}
      />
    )
  if (tab === "file")
    return (
      <RuntimeTelemetryTable
        columns={fileColumns}
        data={data?.tab === "file" ? data : undefined}
        emptyText={emptyText}
      />
    )
  return (
    <RuntimeTelemetryTable
      columns={networkColumns}
      data={data?.tab === "network" ? data : undefined}
      emptyText={emptyText}
    />
  )
}
