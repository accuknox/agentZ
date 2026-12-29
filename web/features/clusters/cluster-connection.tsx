import { Activity, Blocks, ChevronRight, CircleAlert, Plug } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Status } from "@/components/status"
import { Button } from "@/components/ui/button"
import {
  RelativeDateTime,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import type { Cluster } from "@/lib/gateway/client"
import { ClusterSheet } from "./cluster-sheet"

const connections: Record<Cluster["connection"]["state"], string> = {
  never_connected: "Not connected yet",
  connected: "Connected",
  disconnected: "Not connected",
  incompatible: "Incompatible version",
}

const readinessLabels = { ready: "Ready", not_ready: "Not ready", unknown: "Not reported yet" }

export function ClusterConnection({ cluster }: { cluster: Cluster }) {
  const { availability, connection, enrollment } = cluster
  const connected = connection.state === "connected"
  const { features, readiness } = connection
  const failures = readiness.checks.filter(({ ready }) => !ready)
  let readinessStatus: "pending" | "succeeded" | "failed" = "pending"
  if (connected && readiness.state !== "unknown") {
    readinessStatus = readiness.state === "ready" ? "succeeded" : "failed"
  }
  const warnings = new Set<string>()
  const { code, message } = availability
  // Failed checks explain a cluster that is not ready more precisely.
  const unexplained =
    code === "offline" || code === "incompatible" || (code === "not_ready" && !failures.length)
  if (enrollment?.state === "active" && message && unexplained) warnings.add(message)
  if (connection.guidance) warnings.add(connection.guidance)
  for (const check of failures) warnings.add(check.message)
  for (const feature of features) {
    if (feature.state === "incompatible") warnings.add(feature.guidance ?? feature.label)
  }

  return (
    <section aria-label="Worker health" className="space-y-4 border-t px-4 py-4 md:px-6">
      <dl className="grid grid-cols-3 gap-2 text-sm">
        <div className="space-y-1">
          <dt className="flex items-center gap-1.5 font-medium">
            <Plug aria-hidden className="size-3.5 shrink-0 text-primary" />
            Connection
          </dt>
          <dd>
            <Status
              status={connected ? "succeeded" : "failed"}
              className="whitespace-normal"
              label={connections[connection.state]}
            />
          </dd>
        </div>
        <div className="space-y-1">
          <dt className="flex items-center gap-1.5 font-medium">
            <Activity aria-hidden className="size-3.5 shrink-0 text-chart-4" />
            {connected ? "Readiness" : "Last readiness"}
          </dt>
          <dd className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
            <Status
              status={readinessStatus}
              className="whitespace-normal"
              label={readinessLabels[readiness.state]}
            />
            {readiness.observed_at ? <RelativeDateTime value={readiness.observed_at} /> : null}
          </dd>
        </div>
        <div>
          <dt className="flex items-center gap-1.5 font-medium">
            <Blocks aria-hidden className="size-3.5 shrink-0 text-primary" />
            {connected ? "Features" : "Last reported features"}
          </dt>
          <dd>
            <FeatureSupport cluster={cluster} />
          </dd>
        </div>
      </dl>
      {warnings.size ? (
        <Alert variant="warning">
          <CircleAlert aria-hidden />
          <AlertDescription>
            {[...warnings].map((message) => (
              <p key={message}>{message}</p>
            ))}
          </AlertDescription>
        </Alert>
      ) : null}
      {connection.update_notice ? (
        <Alert variant="info">
          <CircleAlert aria-hidden />
          {!connected ? <AlertTitle>Last reported update</AlertTitle> : null}
          <AlertDescription>{connection.update_notice}</AlertDescription>
        </Alert>
      ) : null}
    </section>
  )
}

const support = {
  available: { status: "succeeded", label: "Supported" },
  incompatible: { status: "failed", label: "Incompatible" },
  unknown: { status: "pending", label: "Unknown" },
} as const

function FeatureSupport({ cluster }: { cluster: Cluster }) {
  const { features, state } = cluster.connection
  const connected = state === "connected"
  const available = features.filter(({ state }) => state === "available").length
  return features.every(({ state }) => state === "unknown") ? (
    <span className="text-xs text-muted-foreground">Not reported yet</span>
  ) : (
    <ClusterSheet
      title={connected ? "Features" : "Last reported features"}
      description={cluster.name}
      trigger={
        <Button variant="link" size="xs" className="h-auto px-0 text-left whitespace-normal">
          {available} of {features.length} supported <ChevronRight aria-hidden />
        </Button>
      }
    >
      <Table className="w-full">
        <TableHeader>
          <TableRow>
            <TableHead>Feature</TableHead>
            <TableHead>Support</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {features.map(({ name, label, state }) => (
            <TableRow key={name}>
              <TableCell className="font-medium whitespace-normal">{label}</TableCell>
              <TableCell>
                <Status {...support[state]} />
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </ClusterSheet>
  )
}
