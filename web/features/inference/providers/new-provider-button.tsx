"use client"
import { InferenceSheetSkeleton } from "../inference-sheet-skeleton"
import dynamic from "next/dynamic"

import * as React from "react"
import { Plus } from "lucide-react"
import { Button } from "@/components/ui/button"
import type { InferenceProviderActionScope } from "@/features/inference/providers/actions"
import { resourceLabels } from "@/lib/resource-labels"
const ProviderSheet = dynamic(() => import("./provider-sheet").then((m) => m.ProviderSheet))

/** NewInferenceProviderButton opens an empty provider sheet. */
export function NewInferenceProviderButton({ scope }: { scope: InferenceProviderActionScope }) {
  const [open, setOpen] = React.useState(false)

  return (
    <>
      <Button onClick={() => setOpen(true)}>
        <Plus />
        {resourceLabels.inference.action}
      </Button>
      {open && (
        <React.Suspense fallback={<InferenceSheetSkeleton onOpenChange={setOpen} />}>
          <ProviderSheet open={open} onOpenChange={setOpen} scope={scope} />
        </React.Suspense>
      )}
    </>
  )
}
