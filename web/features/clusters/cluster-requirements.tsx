"use client"

import {
  ClipboardList,
  Container,
  Network,
  Box,
  HardDrive,
  Database,
  Cable,
  FileKey,
  LockKeyhole,
  Route,
  ListStart,
  Workflow,
} from "lucide-react"
import { Button } from "@/components/ui/button"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { ClusterSheet } from "./cluster-sheet"

const requirements = [
  [Container, "Kubernetes", "1.36 or later, with cluster-admin access, Helm and kubectl"],
  [Network, "Network", "Outbound TCP 443 to both invitation addresses. No TLS interception."],
  [Cable, "Cilium", "Cluster CNI with DNS proxy enabled"],
  [HardDrive, "StorageClass", "ReadWriteOncePod support"],
  [Database, "Object storage", "S3-compatible bucket with If-None-Match support"],
  [Box, "OCI registry", "Reachable from build pods and all nodes"],
  [FileKey, "cert-manager", "A selfsigned ClusterIssuer"],
  [LockKeyhole, "Secrets", "External Secrets Operator and OpenBao KV v2 with Kubernetes auth"],
  [Route, "AgentGateway", "Dedicated instance in agentgateway-system with the AgentZ proxy image"],
  [ListStart, "Kueue", "Pod integration for workspace namespaces with admissionFairSharing"],
  [Workflow, "Argo Workflows", "Instance ID agentz and the artifact plugin"],
] as const

export function ClusterRequirements() {
  return (
    <ClusterSheet
      title="Requirements"
      description="Install before the worker."
      trigger={
        <Button type="button" variant="link" size="sm" className="h-6 px-0">
          <ClipboardList aria-hidden />
          Requirements
        </Button>
      }
    >
      <Table className="w-full">
        <TableHeader>
          <TableRow>
            <TableHead>Component</TableHead>
            <TableHead>Requirement</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {requirements.map(([Icon, name, detail]) => (
            <TableRow key={name}>
              <TableCell className="font-medium">
                <span className="flex items-center gap-2">
                  <Icon aria-hidden className="size-4 shrink-0 text-muted-foreground" />
                  {name}
                </span>
              </TableCell>
              <TableCell className="py-3 wrap-anywhere whitespace-normal">{detail}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </ClusterSheet>
  )
}
