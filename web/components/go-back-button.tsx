"use client"

import { ArrowLeft } from "lucide-react"
import { Button } from "@/components/ui/button"

export function GoBackButton() {
  return (
    <Button onClick={() => window.history.back()} type="button" variant="outline">
      <ArrowLeft data-icon="inline-start" />
      Go back
    </Button>
  )
}
