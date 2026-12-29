"use client"

import { type ReactNode, useRef, useState } from "react"
import { Activity, ArrowRight, Blocks, ClipboardList, KeyRound, Mail, Server } from "lucide-react"
import { Button } from "@/components/ui/button"
import { WizardStepNav } from "@/components/interior/wizard-steps"
import { useReducedMotion } from "@/hooks/use-media-query"
import type { Cluster } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"
import { ClusterReadiness } from "./cluster-connection"
import { ClusterKeyApproval } from "./cluster-encryption-key"
import { ClusterAccess } from "./cluster-placement"
import { prerequisitesGuide, SetupPanel, WorkerStatus } from "./cluster-setup"

export function ClusterJourney({
  addresses = [],
  cluster,
  children,
  canRegister,
  orgSlug,
}: {
  addresses?: string[]
  cluster?: Cluster
  children?: ReactNode
  canRegister: boolean
  orgSlug: string
}) {
  const state = cluster?.enrollment?.state
  const active = state === "active"
  const waiting = state === "pending"
  const connected = active && cluster?.connection.state === "connected"
  const ready = connected && cluster?.connection.readiness.state === "ready"
  const approved = Boolean(cluster?.encryption_key?.active)
  const enabled = Boolean(cluster?.placement_enabled)
  const [prepared, setPrepared] = useState(false)
  const steps = [
    { title: "Register", icon: Server, done: Boolean(cluster), message: "Register cluster" },
    {
      title: "Prepare",
      icon: ClipboardList,
      done: prepared || Boolean(cluster?.enrollment || cluster?.joined),
      message: "Registered. Install the prerequisites.",
    },
    {
      title: "Invite",
      icon: Mail,
      done: active,
      message: waiting ? "Waiting for worker" : "Prerequisites installed. Create an invitation.",
    },
    {
      title: "Ready",
      icon: Activity,
      done: ready,
      message: "Worker connected. Waiting for readiness.",
    },
    {
      title: "Key",
      icon: KeyRound,
      done: approved,
      message: "Worker ready. Encryption key not approved.",
    },
    {
      title: "Access",
      icon: Blocks,
      done: enabled,
      message: "Key approved. New workspaces disabled.",
    },
  ]
  const index = steps.findIndex((step) => !step.done)
  const current = steps[index]
  const complete = !current
  const draining = !enabled && Boolean(cluster?.dependencies?.workspaces)
  const skip =
    Boolean(cluster?.removal) ||
    (active && approved && (draining || (!canRegister && !enabled) || (enabled && !ready)))
  const reduced = useReducedMotion()
  const [lastStep, setLastStep] = useState(skip ? undefined : current?.title)
  if ((skip || (complete && reduced)) && lastStep) setLastStep(undefined)
  if (!skip && current && current.title !== lastStep) setLastStep(current.title)
  const content = useRef<HTMLDivElement>(null)
  let setup: ReactNode
  if (cluster && !skip) {
    switch (current?.title) {
      case "Prepare":
        if (canRegister)
          setup = <ClusterPrepare addresses={addresses} onContinue={() => setPrepared(true)} />
        break
      case "Ready":
        setup = <ClusterReadiness cluster={cluster} />
        break
      case "Key":
        setup = <ClusterKeyApproval cluster={cluster} orgSlug={orgSlug} />
        break
      case "Access":
        setup = <ClusterAccess clusterId={cluster.id} orgSlug={orgSlug} />
    }
  }

  let issue: string | undefined
  if (state === "expired") issue = "Invitation expired"
  if (state === "rejected") issue = "Join rejected"
  if (state === "disconnected") issue = cluster?.joined ? "Disconnected" : "Invitation canceled"
  if (active && !connected) issue = "Worker not connected"
  if (connected && cluster?.connection.readiness.state === "not_ready")
    issue = "Worker connected. Not ready."

  return (
    <>
      <span className="sr-only" role="status" aria-atomic="true">
        {skip ? null : (issue ?? current?.message ?? "Setup complete")}
      </span>
      {lastStep ? (
        <div
          className={cn(
            "border-t",
            !cluster && "border-b",
            complete &&
              "animate-out duration-300 fill-mode-forwards [animation-delay:700ms] fade-out slide-out-to-top-1"
          )}
          onAnimationEnd={(event) => {
            if (!complete || event.target !== event.currentTarget) return
            const offset = event.currentTarget.offsetHeight
            setLastStep(undefined)
            content.current?.animate(
              [{ transform: `translateY(${offset}px)` }, { transform: "translateY(0)" }],
              { duration: 300, easing: "ease-out" }
            )
          }}
        >
          <div className="py-5 @lg:py-6">
            <WizardStepNav
              label="Cluster setup"
              currentIndex={index}
              steps={steps.map((step) => ({ ...step, id: step.title }))}
              issue={Boolean(issue)}
            />
          </div>
        </div>
      ) : null}
      {children ? <div ref={content}>{setup ?? children}</div> : null}
    </>
  )
}

function ClusterPrepare({
  addresses,
  onContinue,
}: {
  addresses: string[]
  onContinue: () => void
}) {
  return (
    <SetupPanel
      description="Install the prerequisites on your cluster before you invite it."
      id="cluster-prepare"
      actions={
        <Button onClick={onContinue} type="button">
          Prerequisites installed
          <ArrowRight data-icon="inline-end" />
        </Button>
      }
      guide={prerequisitesGuide}
      status={<WorkerStatus label="No worker connected" state="offline" />}
      title="Prepare the cluster"
    >
      {addresses.length ? (
        <div className="space-y-2">
          <p className="text-sm font-medium">Allow outbound access to</p>
          <ul className="flex flex-wrap gap-2">
            {addresses.map((address) => (
              <li key={address}>
                <code className="inline-flex rounded-md border bg-muted/40 px-2.5 py-1.5 font-mono text-xs text-foreground">
                  {address}
                </code>
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </SetupPanel>
  )
}
