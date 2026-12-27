"use client"
import { InferenceSheetSkeleton } from "../inference-sheet-skeleton"
import dynamic from "next/dynamic"
import * as React from "react"
import { FeatureButton } from "@/components/cluster-features"
import { Plus } from "lucide-react"
import type { InferenceProvider } from "@/lib/gateway/client"
import type { InferencePoolActionScope } from "@/features/inference/pools/actions"
const PoolSheet = dynamic(() => import("./pool-sheet").then((m) => m.PoolSheet))
export function NewInferencePoolButton({
  providers,
  scope,
}: {
  providers: InferenceProvider[]
  scope: InferencePoolActionScope
}) {
  const [open, setOpen] = React.useState(false)

  return (
    <>
      <FeatureButton requires="Inference" onClick={() => setOpen(true)}>
        <Plus />
        New pool
      </FeatureButton>
      {open && (
        <React.Suspense fallback={<InferenceSheetSkeleton pool onOpenChange={setOpen} />}>
          <PoolSheet open={open} providers={providers} scope={scope} onOpenChange={setOpen} />
        </React.Suspense>
      )}
    </>
  )
}
