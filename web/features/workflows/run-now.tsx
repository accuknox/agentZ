"use client"

import dynamic from "next/dynamic"
import { useState, type ComponentProps } from "react"
import { Play } from "lucide-react"
import { FeatureButton } from "@/components/cluster-features"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetFooter,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import { InputsSkeleton, TimeoutSkeleton } from "./form-skeleton"
import type { RunNowForm as RunNowFormType } from "./run-now-form"

const RunNowForm = dynamic(() => import("./run-now-form").then((module) => module.RunNowForm), {
  loading: () => (
    <div role="status" aria-label="Loading run settings" className="flex min-h-0 flex-1 flex-col">
      <SheetBody className="flex flex-col gap-4">
        <InputsSkeleton />
        <TimeoutSkeleton />
      </SheetBody>
      <SheetFooter>
        <Skeleton className="h-8 w-full rounded-lg" />
      </SheetFooter>
    </div>
  ),
})

export function RunNow({
  title,
  disabled,
  ...form
}: Omit<ComponentProps<typeof RunNowFormType>, "onStarted"> & {
  title: string
  disabled: boolean
}) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <FeatureButton
        requires="Workflows"
        size="sm"
        disabled={disabled}
        onClick={() => setOpen(true)}
      >
        <Play data-icon="inline-start" />
        Run now
      </FeatureButton>
      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent size="half">
          <SheetHeader>
            <SheetTitle>Run {title}</SheetTitle>
            <SheetDescription>Start a run now with these settings.</SheetDescription>
          </SheetHeader>
          <RunNowForm {...form} onStarted={() => setOpen(false)} />
        </SheetContent>
      </Sheet>
    </>
  )
}
