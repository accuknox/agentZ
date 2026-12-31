"use client"

import type { ReactElement, ReactNode } from "react"
import { DialogTrigger } from "@/components/ui/dialog"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"

export function ClusterSheet({
  trigger,
  title,
  description,
  children,
}: {
  trigger: ReactElement
  title: string
  description: string
  children: ReactNode
}) {
  return (
    <Sheet>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <SheetContent size="md" className="gap-0">
        <SheetHeader>
          <SheetTitle>{title}</SheetTitle>
          <SheetDescription className="wrap-anywhere">{description}</SheetDescription>
        </SheetHeader>
        <SheetBody className="divide-y px-0">{children}</SheetBody>
      </SheetContent>
    </Sheet>
  )
}
