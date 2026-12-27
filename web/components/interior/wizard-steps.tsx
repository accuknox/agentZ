"use client"

import { isValidElement, type ReactElement, type ReactNode, type Ref } from "react"
import { Check, CircleAlert } from "lucide-react"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"
import type { LucideIcon } from "lucide-react"

export type WizardStep = {
  id: string
  title: string
  icon: LucideIcon | ReactElement
  done?: boolean
}

export function WizardPanel({
  children,
  direction,
  stepKey,
}: {
  children: ReactNode
  direction: number
  stepKey: string | number
}) {
  return (
    <div className="relative w-full min-w-0 flex-1 bg-card">
      <div className="flex h-full min-w-0 flex-col px-4 pb-4 sm:px-6 sm:pb-6">
        <div
          key={stepKey}
          className={cn(
            "flex min-h-full w-full min-w-0 flex-col",
            direction !== 0 && "animate-in duration-200 ease-out fade-in-0",
            direction > 0 && "slide-in-from-right-6",
            direction < 0 && "slide-in-from-left-6"
          )}
        >
          {children}
        </div>
      </div>
    </div>
  )
}

export function WizardStepNav<TStep extends WizardStep>({
  canVisitStepAction,
  currentIndex,
  onStepSelectAction,
  steps,
  label = "Steps",
  issue,
  waiting,
  ref,
}: {
  canVisitStepAction?: (step: TStep, index: number) => boolean
  currentIndex: number
  onStepSelectAction?: (step: TStep, index: number) => void
  steps: readonly TStep[]
  label?: string
  issue?: boolean
  waiting?: boolean
  ref?: Ref<HTMLOListElement>
}) {
  return (
    <div className="@container w-full">
      <ol
        ref={ref}
        aria-label={label}
        className="grid px-2 text-[clamp(0.625rem,2.85cqw,0.75rem)] [--step:clamp(2.5rem,12.5cqw,3rem)] md:px-4 @xl:text-sm @xl:[--step:3.5rem]"
        style={{ gridTemplateColumns: `var(--step) repeat(${steps.length - 1},minmax(0,1fr))` }}
      >
        {steps.map((step, index) => {
          const { title, icon: Icon, done } = step
          const selected = index === currentIndex
          const failed = selected && issue
          const content = (
            <>
              <span
                aria-hidden
                className={cn(
                  "relative grid size-(--step) place-items-center",
                  failed
                    ? "text-warning-foreground"
                    : selected || done
                      ? "text-primary"
                      : "text-muted-foreground"
                )}
              >
                {selected && waiting ? (
                  <span
                    data-halo
                    className="absolute size-10 rounded-full border border-primary/50 bg-primary/10 @xl:size-14"
                  />
                ) : null}
                {isValidElement(Icon) ? (
                  Icon
                ) : (
                  <span
                    className={cn(
                      "grid size-8 place-items-center rounded-full @xl:size-10",
                      failed
                        ? "bg-warning/10"
                        : selected
                          ? "bg-primary text-primary-foreground ring-4 ring-primary/10"
                          : done
                            ? "bg-primary/10"
                            : "bg-muted"
                    )}
                  >
                    <Icon className="size-4 @xl:size-5" />
                  </span>
                )}
                <span
                  className={cn(
                    "absolute right-0.5 bottom-1 grid size-4 place-items-center rounded-full bg-success text-background ring-2 ring-background motion-safe:transition-[scale,opacity] motion-safe:duration-300 motion-safe:ease-out",
                    done ? "delay-200" : "scale-0 opacity-0"
                  )}
                >
                  <Check className="size-3" strokeWidth={3} />
                </span>
                {failed ? (
                  <CircleAlert className="absolute right-0 bottom-1 size-4 rounded-full bg-background" />
                ) : null}
              </span>
              <span
                className={cn(
                  "text-center leading-tight whitespace-normal",
                  selected ? "font-semibold" : "text-muted-foreground",
                  selected && !failed && "text-primary"
                )}
              >
                {title}
                {done ? <span className="sr-only"> complete</span> : null}
              </span>
            </>
          )
          return (
            <li
              key={step.id}
              className="relative flex min-w-0 justify-end"
              aria-current={!onStepSelectAction && selected ? "step" : undefined}
            >
              {index > 0 ? (
                <span
                  aria-hidden
                  className="@container absolute top-[calc(var(--step)/2)] right-(--step) left-0 h-0.5 overflow-hidden rounded-full bg-border @xl:right-15 @xl:left-1"
                >
                  <span
                    className={cn(
                      "block h-full origin-left bg-primary motion-safe:transition-transform motion-safe:duration-500",
                      !(done && steps[index - 1]?.done) && "scale-x-0"
                    )}
                  />
                  {selected && waiting ? (
                    <span
                      data-signal
                      className="absolute inset-0 max-w-16 bg-linear-to-r from-transparent via-primary to-transparent"
                    />
                  ) : null}
                </span>
              ) : null}

              {onStepSelectAction ? (
                <Button
                  className="h-auto w-(--step) shrink-0 flex-col justify-start gap-1 border-0 p-0 text-[length:inherit] font-normal disabled:opacity-100 [&:not(.rounded-full)]:min-w-0"
                  variant="plain"
                  type="button"
                  id={`wizard-step-${step.id}`}
                  aria-current={selected ? "step" : undefined}
                  disabled={!canVisitStepAction?.(step, index)}
                  onClick={() => onStepSelectAction(step, index)}
                >
                  {content}
                </Button>
              ) : (
                <span className="flex w-(--step) shrink-0 flex-col items-center gap-1">
                  {content}
                </span>
              )}
            </li>
          )
        })}
      </ol>
    </div>
  )
}
