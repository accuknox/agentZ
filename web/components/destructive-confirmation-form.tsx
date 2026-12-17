"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { useActionState, useId } from "react"
import { useRouter } from "@bprogress/next/app"
import Link from "next/link"
import {
  Blocks,
  Bot,
  ChevronDown,
  CircleAlert,
  KeyRound,
  Link2,
  Share2,
  Shield,
  UserX,
  type LucideIcon,
} from "lucide-react"
import { toast } from "sonner"
import { AlertDescription, AlertTitle, Alert } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { DialogFooter } from "@/components/ui/dialog"
import { TruncatedText } from "@/components/ui/tooltip"
import type { DestructiveConfirmationProps } from "@/components/destructive-confirmation-dialog"
import type { DestructiveImpactItem } from "@/data/operations"
import { cn } from "@/lib/utils"

const groupIcons: Record<DestructiveImpactItem["group"], LucideIcon> = {
  "Access loss": UserX,
  "Agent shares": Share2,
  "API keys": KeyRound,
  Consumers: Link2,
  "Organization resources": Blocks,
  "Owned Agents": Bot,
  Roles: Shield,
}

const severityTones: Record<DestructiveImpactItem["severity"], string> = {
  critical: "text-destructive",
  warning: "text-warning-foreground",
  info: "text-muted-foreground",
}

export function DestructiveConfirmationForm({
  action,
  fingerprint,
  icon: Icon,
  items,
  kind,
  onCancel,
  submitLabel,
  successMessage,
}: Pick<
  DestructiveConfirmationProps,
  "action" | "fingerprint" | "items" | "submitLabel" | "successMessage"
> & {
  icon: LucideIcon
  kind: "delete" | "disable"
  onCancel: () => void
}) {
  const router = useRouter()
  const id = useId()
  const [state, formAction, pending] = useActionState<
    Awaited<ReturnType<DestructiveConfirmationProps["action"]>>,
    FormData
  >(async (state, formData) => {
    const result = await action(state, formData)
    if (result.href) {
      toast.success(successMessage)
      router.push(result.href)
    }
    return result
  }, {})
  const impact = [...Map.groupBy(state.items ?? items, ({ group }) => group)]
  const total = impact.reduce((count, [, groupItems]) => count + groupItems.length, 0)

  return (
    <form action={formAction} className="contents">
      <input type="hidden" name="fingerprint" value={state.fingerprint ?? fingerprint} />
      {state.error ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertTitle>
            {kind === "disable" ? "Membership was not disabled" : "Deletion failed"}
          </AlertTitle>
          <AlertDescription>{state.error}</AlertDescription>
        </Alert>
      ) : null}
      {impact.length ? (
        <section
          aria-labelledby={`${id}-impact`}
          className="-mx-4 -mb-4 flex min-w-0 flex-col border-t"
        >
          <div className="flex items-baseline justify-between gap-3 border-b bg-muted/30 px-4 py-2">
            <h3 id={`${id}-impact`} className="text-xs font-medium text-muted-foreground">
              What changes
            </h3>
            <span className="text-xs text-muted-foreground tabular-nums">
              {total} {total === 1 ? "item" : "items"}
            </span>
          </div>
          <div className="max-h-80 divide-y overflow-y-auto overscroll-contain">
            {impact.map(([group, groupItems]) => (
              <ImpactGroup
                key={group}
                group={group}
                items={groupItems}
                open={impact.length === 1 || groupItems.some((item) => item.severity !== "info")}
              />
            ))}
          </div>
        </section>
      ) : null}

      <DialogFooter>
        <Button onClick={onCancel} type="button" variant="outline" disabled={pending}>
          Cancel
        </Button>
        {kind === "delete" ? (
          <HoldToConfirm pending={pending} type="submit" variant="destructive">
            <Icon data-icon="inline-start" />
            Hold to {submitLabel.toLowerCase()}
          </HoldToConfirm>
        ) : (
          <LoadingButton pending={pending} type="submit" variant="destructive">
            <Icon data-icon="inline-start" />
            {pending ? "Disabling..." : submitLabel}
          </LoadingButton>
        )}
      </DialogFooter>
    </form>
  )
}

function ImpactGroup({
  group,
  items,
  open,
}: {
  group: DestructiveImpactItem["group"]
  items: DestructiveImpactItem[]
  open: boolean
}) {
  const Icon = groupIcons[group]
  const severity =
    (["critical", "warning"] as const).find((level) =>
      items.some((item) => item.severity === level)
    ) ?? "info"
  const outcomes = [...Map.groupBy(items, ({ detail }) => detail)]
  const shared = outcomes.length === 1 ? items[0]?.detail : undefined

  return (
    <details className="group/impact" open={open}>
      <summary className="flex cursor-pointer list-none items-start gap-3 px-4 py-3 hover:bg-muted/40 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring [&::-webkit-details-marker]:hidden">
        <Icon
          aria-hidden="true"
          className={cn("mt-0.5 size-4 shrink-0", severityTones[severity])}
        />
        <span className="flex min-w-0 flex-1 flex-col gap-0.5">
          <span className="font-medium">{group}</span>
          {shared ? <span className="text-xs text-muted-foreground">{shared}</span> : null}
        </span>
        <Badge variant="secondary" className="mt-0.5 tabular-nums">
          {items.length}
        </Badge>
        <ChevronDown
          aria-hidden="true"
          className="mt-1 size-4 shrink-0 text-muted-foreground transition-transform group-open/impact:rotate-180 motion-reduce:transition-none"
        />
      </summary>
      <div className="flex min-w-0 flex-col gap-3 pr-4 pb-3 pl-11">
        {outcomes.map(([detail, outcomeItems]) => (
          <div key={detail} className="flex min-w-0 flex-col gap-1">
            {shared ? null : <p className="text-xs text-muted-foreground">{detail}</p>}
            <ul className="flex min-w-0 flex-col">
              {outcomeItems.map((item) => (
                <li key={item.id} className="flex min-w-0 items-center gap-3 py-1">
                  {item.href ? (
                    <Link
                      className="flex min-w-0 underline-offset-4 hover:underline"
                      href={item.href}
                    >
                      <TruncatedText value={item.label} />
                    </Link>
                  ) : (
                    <TruncatedText className="min-w-0" value={item.label} />
                  )}
                  {item.context ? (
                    <TruncatedText
                      className="ml-auto max-w-1/2 min-w-0 shrink-0 text-xs text-muted-foreground"
                      value={item.context}
                    />
                  ) : null}
                </li>
              ))}
            </ul>
          </div>
        ))}
      </div>
    </details>
  )
}
