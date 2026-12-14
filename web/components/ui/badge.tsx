import * as React from "react"
import { cva, type VariantProps } from "class-variance-authority"

import { cn } from "@/lib/utils"

const badgeVariants = cva(
  "group/badge inline-flex h-5 w-fit shrink-0 items-center justify-center gap-1 overflow-hidden rounded-4xl border border-transparent px-2 py-0.5 text-xs font-medium whitespace-nowrap transition-[background-color,border-color,color,box-shadow] outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background has-data-[icon=inline-end]:pr-1.5 has-data-[icon=inline-start]:pl-1.5 aria-invalid:border-destructive aria-invalid:ring-destructive/20 dark:aria-invalid:ring-destructive/40 [&>svg]:pointer-events-none [&>svg]:size-3!",
  {
    variants: {
      variant: {
        default: "bg-primary text-primary-foreground [a]:hover:bg-primary/80",
        secondary: "bg-secondary text-secondary-foreground [a]:hover:bg-secondary/80",
        destructive:
          "bg-destructive/10 text-destructive dark:bg-destructive/15 [a]:hover:bg-destructive/15 dark:[a]:hover:bg-destructive/20",
        success: "bg-success/10 text-success-foreground dark:bg-success/20 [a]:hover:bg-success/20",
        warning: "bg-warning/10 text-warning-foreground dark:bg-warning/20 [a]:hover:bg-warning/20",
        pending: "bg-muted text-muted-foreground [a]:hover:bg-muted/80",
        outline: "border-border text-foreground [a]:hover:bg-muted [a]:hover:text-muted-foreground",
        plain: "h-auto rounded-none border-0 bg-transparent p-0 text-muted-foreground",
        successPlain: "h-auto rounded-none border-0 bg-transparent p-0 text-success-foreground",
        warningPlain: "h-auto rounded-none border-0 bg-transparent p-0 text-warning-foreground",
        destructivePlain: "h-auto rounded-none border-0 bg-transparent p-0 text-destructive",
      },
    },
    defaultVariants: {
      variant: "default",
    },
  }
)

function Badge({
  className,
  variant = "default",
  ...props
}: React.ComponentProps<"span"> & VariantProps<typeof badgeVariants>) {
  return (
    <span
      data-slot="badge"
      data-variant={variant}
      className={cn(badgeVariants({ variant }), className)}
      {...props}
    />
  )
}

export { Badge }
