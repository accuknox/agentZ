"use client"

import { Activity, Blocks, ClipboardList, KeyRound, Mail, Server } from "lucide-react"
import { WizardStepNav } from "@/components/interior/wizard-steps"

export const clusterSteps = (
  [
    { title: "Register", icon: Server, message: "Register cluster" },
    { title: "Prepare", icon: ClipboardList, message: "Registered. Install the prerequisites." },
    { title: "Invite", icon: Mail, message: "Prerequisites installed. Create an invitation." },
    { title: "Ready", icon: Activity, message: "Worker connected. Waiting for readiness." },
    { title: "Key", icon: KeyRound, message: "Worker ready. Encryption key not approved." },
    { title: "Access", icon: Blocks, message: "Key approved. New workspaces disabled." },
  ] as const
).map((step) => ({ ...step, id: step.title }))

export function RegistrationSteps() {
  return (
    <div className="border-y py-5 @lg:py-6">
      <WizardStepNav label="Cluster setup" currentIndex={0} steps={clusterSteps} />
    </div>
  )
}
