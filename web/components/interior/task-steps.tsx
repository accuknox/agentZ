"use client"

import type { Todo } from "@/features/transcript/timeline"
import { cn } from "@/lib/utils"

export function TaskSteps({ todos }: { todos: Todo[] }) {
  return (
    <div className="mt-1 flex flex-col gap-1">
      {todos.map((todo, index) => {
        const terminal = todo.status === "completed" || todo.status === "cancelled"
        return (
          <div className="flex items-start gap-2 text-sm" key={`${todo.content}-${index}`}>
            <span
              aria-hidden="true"
              className={cn(
                "mt-0.5 size-2.5 shrink-0 rounded-full border",
                terminal
                  ? "border-primary bg-primary"
                  : todo.status === "in_progress"
                    ? "border-primary motion-safe:animate-pulse"
                    : "border-muted-foreground"
              )}
            />
            <span
              className={cn(
                "min-w-0 wrap-break-word text-foreground",
                terminal && "text-muted-foreground line-through"
              )}
            >
              {todo.content}
            </span>
          </div>
        )
      })}
    </div>
  )
}
