import * as React from "react"

import { cn } from "@/lib/utils"
export { RelativeDateTime } from "@/components/relative-date-time"

function Table({
  className,
  pageGutters,
  ...props
}: React.ComponentProps<"table"> & { pageGutters?: boolean }) {
  return (
    <div
      data-slot="table-container"
      className="relative w-full max-w-full min-w-0 overflow-x-auto overflow-y-hidden overscroll-x-contain"
    >
      <table
        data-slot="table"
        className={cn(
          "w-max min-w-full table-auto caption-bottom text-sm [&_thead_tr]:bg-muted/25 [&_thead_tr:hover]:bg-muted/25",
          pageGutters && "md:[&_tr>:first-child]:pl-6 md:[&_tr>:last-child]:pr-6",
          className
        )}
        {...props}
      />
    </div>
  )
}

function TableHeader({ className, ...props }: React.ComponentProps<"thead">) {
  return <thead data-slot="table-header" className={cn("[&_tr]:border-0", className)} {...props} />
}

function TableBody({ className, ...props }: React.ComponentProps<"tbody">) {
  return (
    <tbody
      data-slot="table-body"
      className={cn("[&_tr:last-child]:border-0", className)}
      {...props}
    />
  )
}

function TableRow({ className, ...props }: React.ComponentProps<"tr">) {
  return (
    <tr
      data-slot="table-row"
      className={cn(
        "border-b bg-background transition-colors hover:bg-muted/30 has-aria-expanded:bg-muted/30 data-[state=selected]:bg-muted/40",
        className
      )}
      {...props}
    />
  )
}

function TableHead({ className, ...props }: React.ComponentProps<"th">) {
  return (
    <th
      data-slot="table-head"
      className={cn(
        "h-9 border-b px-4 text-left align-middle text-xs font-medium whitespace-nowrap text-muted-foreground [&:has([role=checkbox])]:pr-0",
        className
      )}
      {...props}
    />
  )
}

function TableCell({ children, className, ...props }: React.ComponentProps<"td">) {
  const empty = children === null || children === undefined || children === ""

  return (
    <td
      data-slot="table-cell"
      className={cn(
        "h-12 px-4 py-1.5 align-middle whitespace-nowrap [&:has([role=checkbox])]:pr-0",
        className
      )}
      {...props}
    >
      {empty ? <EmptyValue /> : children}
    </td>
  )
}

/** EmptyValue renders the standard placeholder for unavailable table data. */
function EmptyValue() {
  return (
    <span className="text-muted-foreground">
      <span aria-hidden="true">—</span>
      <span className="sr-only">None</span>
    </span>
  )
}

export { EmptyValue, Table, TableHeader, TableBody, TableHead, TableRow, TableCell }
