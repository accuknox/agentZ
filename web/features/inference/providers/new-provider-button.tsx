"use client"
import { InferenceSheetSkeleton } from "../inference-sheet-skeleton"
import dynamic from "next/dynamic"

import * as React from "react"
import { Plus } from "lucide-react"
import { FeatureButton } from "@/components/cluster-features"
import type { GatewayScope } from "@/lib/gateway/call"
import { resourceLabels } from "@/lib/resource-labels"
const ProviderSheet = dynamic(() => import("./provider-sheet").then((m) => m.ProviderSheet))

/** NewInferenceProviderButton opens an empty provider sheet. */
export function NewInferenceProviderButton({ scope }: { scope: GatewayScope }) {
  const [open, setOpen] = React.useState(false)

  return (
    <>
      <FeatureButton requires="Inference" onClick={() => setOpen(true)}>
        <Plus />
        {resourceLabels.inference.action}
      </FeatureButton>
      {open && (
        <React.Suspense fallback={<InferenceSheetSkeleton onOpenChange={setOpen} />}>
          <ProviderSheet open={open} onOpenChange={setOpen} scope={scope} />
        </React.Suspense>
      )}
    </>
  )
}
