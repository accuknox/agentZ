import type { InferenceProviderKind } from "@/lib/gateway/client"
import type * as React from "react"

export function isSubscriptionProvider(kind: InferenceProviderKind) {
  return kind === "OpenAICodex" || kind === "ClaudeSubscription"
}

export function FormSection({
  icon: Icon,
  title,
  description,
  children,
}: {
  icon: React.ComponentType<{ className?: string }>
  title: string
  description?: string
  children: React.ReactNode
}) {
  return (
    <section className="space-y-4">
      <div className="flex items-start gap-2.5">
        <Icon aria-hidden className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
        <div className="min-w-0 space-y-0.5">
          <h2 className="text-sm leading-5 font-medium">{title}</h2>
          {description ? <p className="text-sm text-muted-foreground">{description}</p> : null}
        </div>
      </div>
      {children}
    </section>
  )
}
