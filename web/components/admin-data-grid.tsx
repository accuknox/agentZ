"use client"

import type { Route } from "next"
import {
  columnVisibilityFeature,
  // eslint-disable-next-line no-restricted-imports -- Only tables without manualSorting sort client-side: Projects lists a complete collection.
  createSortedRowModel,
  flexRender,
  rowExpandingFeature,
  rowSelectionFeature,
  rowSortingFeature,
  sortFn_alphanumeric,
  sortFn_text,
  Subscribe,
  tableFeatures,
  type Row,
  type RowData,
  type Table as TanStackTable,
} from "@tanstack/react-table"
import { ArrowDown, ArrowUp, ArrowUpDown } from "lucide-react"
import { Fragment, useLayoutEffect, useRef, useState, type ReactNode } from "react"
import { RoutedTableRow } from "@/components/routed-table-row"
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { cn } from "@/lib/utils"
import { Skeleton } from "@/components/ui/skeleton"

export const adminTableFeatures = tableFeatures({
  columnVisibilityFeature,
  rowExpandingFeature,
  rowSelectionFeature,
  rowSortingFeature,
  sortedRowModel: createSortedRowModel(),
  sortFns: { alphanumeric: sortFn_alphanumeric, text: sortFn_text },
})

export type AdminTableFeatures = typeof adminTableFeatures

type ContainerSize = keyof typeof hiddenClasses

export type AdminColumnLayout = {
  /** Preferred width, given up down to minWidth when space is short. Columns without one share the
   * remaining space and truncate their content down to minWidth. */
  width?: number
  minWidth: number
  contentMaxWidth?: number
  align?: "start" | "center" | "end"
  /** Hides the column while the grid is narrower than this container size, which must hold the
   * minWidth of every column still shown at it. */
  hiddenBelow?: ContainerSize
}

type AdminDataGridProps<T extends RowData> = {
  ariaLabel: string
  className?: string
  rows: T[]
  table: TanStackTable<AdminTableFeatures, T>
  tableClassName?: string
  layout: Record<string, AdminColumnLayout>
  loading?: boolean
  loadingRows?: number
  emptyState: ReactNode
  onRowActivate?: (row: T) => void
  pagination?: ReactNode
  renderSubRow?: (row: T) => ReactNode
  subRowClassName?: string
  rowAriaLabel?: (row: T) => string
  rowCanActivate?: (row: T) => boolean
  rowHref?: (row: T) => Route | undefined
  viewportClassName?: string
}

const hiddenClasses = {
  "@sm": "hidden @sm:table-cell",
  "@md": "hidden @md:table-cell",
  "@lg": "hidden @lg:table-cell",
  "@xl": "hidden @xl:table-cell",
  "@2xl": "hidden @2xl:table-cell",
  "@3xl": "hidden @3xl:table-cell",
  "@4xl": "hidden @4xl:table-cell",
  "@5xl": "hidden @5xl:table-cell",
  "@6xl": "hidden @6xl:table-cell",
  "@7xl": "hidden @7xl:table-cell",
} as const

const shownClasses = {
  "@sm": "@sm:hidden",
  "@md": "@md:hidden",
  "@lg": "@lg:hidden",
  "@xl": "@xl:hidden",
  "@2xl": "@2xl:hidden",
  "@3xl": "@3xl:hidden",
  "@4xl": "@4xl:hidden",
  "@5xl": "@5xl:hidden",
  "@6xl": "@6xl:hidden",
  "@7xl": "@7xl:hidden",
} as const satisfies Record<ContainerSize, string>

/** Shows an element only while `column` is hidden, to fold that column's value into another cell. */
export function whileHidden(column: AdminColumnLayout) {
  return column.hiddenBelow ? shownClasses[column.hiddenBelow] : "hidden"
}

const alignClasses = {
  start: "text-left",
  center: "text-center",
  end: "text-right",
} as const

export function AdminDataGrid<T extends RowData>({
  ariaLabel,
  className,
  emptyState,
  layout,
  loading = false,
  loadingRows = 10,
  onRowActivate,
  pagination,
  renderSubRow,
  subRowClassName,
  rowAriaLabel,
  rowCanActivate,
  rowHref,
  rows,
  table,
  tableClassName,
  viewportClassName,
}: AdminDataGridProps<T>) {
  "use no memo"

  const viewportRef = useRef<HTMLDivElement>(null)
  const tableRef = useRef<HTMLTableElement>(null)
  const [overflowing, setOverflowing] = useState(false)

  useLayoutEffect(() => {
    const viewport = viewportRef.current
    const element = tableRef.current
    if (!viewport || !element) return

    const measure = () => setOverflowing(element.scrollWidth > viewport.clientWidth + 1)
    const observer = new ResizeObserver(measure)
    observer.observe(viewport)
    observer.observe(element)
    measure()
    return () => observer.disconnect()
  }, [rows])

  if (rows.length === 0 && !loading) {
    return (
      <Fragment>
        {emptyState}
        {pagination}
      </Fragment>
    )
  }

  const declaredLayout = (columnId: string) => {
    const columnLayout = layout[columnId]
    if (!columnLayout) throw new Error(`AdminDataGrid column "${columnId}" has no layout`)
    return columnLayout
  }
  const cell = (row: Row<AdminTableFeatures, T>) =>
    row.getVisibleCells().map((item) => {
      const columnLayout = declaredLayout(item.column.id)

      return (
        <TableCell
          className={cn(
            alignClasses[columnLayout.align ?? "start"],
            columnLayout.hiddenBelow && hiddenClasses[columnLayout.hiddenBelow]
          )}
          key={item.id}
          style={{
            minWidth: columnLayout.minWidth,
            width: columnLayout.width,
          }}
        >
          {columnLayout.width === undefined ? (
            // A minmax(0, 1fr) track has no min-content width, so the column can shrink to minWidth.
            <div className="grid grid-cols-1" style={{ maxWidth: columnLayout.contentMaxWidth }}>
              <div className="overflow-x-clip text-ellipsis">
                {flexRender(item.column.columnDef.cell, item.getContext())}
              </div>
            </div>
          ) : (
            <div className="min-w-0" style={{ maxWidth: columnLayout.contentMaxWidth }}>
              {flexRender(item.column.columnDef.cell, item.getContext())}
            </div>
          )}
        </TableCell>
      )
    })

  return (
    <Subscribe source={table.store}>
      {() => (
        <div
          className={cn("flex min-w-0 flex-col gap-4", className)}
          aria-busy={loading || undefined}
        >
          <div
            aria-label={overflowing ? ariaLabel : undefined}
            className={cn(
              "@container w-full min-w-0 overscroll-x-contain border-b",
              overflowing ? "overflow-x-auto" : "overflow-x-clip",
              viewportClassName
            )}
            ref={viewportRef}
            role={overflowing ? "region" : undefined}
            tabIndex={overflowing ? 0 : undefined}
          >
            <table
              aria-label={ariaLabel}
              className={cn("w-full table-auto caption-bottom text-sm", tableClassName)}
              ref={tableRef}
            >
              <TableHeader>
                {table.getHeaderGroups().map((group) => (
                  <TableRow key={group.id}>
                    {group.headers.map((header) => {
                      const columnLayout = declaredLayout(header.column.id)
                      const title =
                        typeof header.column.columnDef.header === "string"
                          ? header.column.columnDef.header
                          : undefined
                      const sorted = header.column.getIsSorted()

                      return (
                        <TableHead
                          aria-sort={
                            sorted === "asc"
                              ? "ascending"
                              : sorted === "desc"
                                ? "descending"
                                : undefined
                          }
                          className={cn(
                            alignClasses[columnLayout.align ?? "start"],
                            columnLayout.hiddenBelow && hiddenClasses[columnLayout.hiddenBelow]
                          )}
                          key={header.id}
                          style={{
                            minWidth: columnLayout.minWidth,
                            width: columnLayout.width,
                          }}
                        >
                          <div
                            className="max-w-full min-w-0 overflow-hidden text-ellipsis whitespace-nowrap"
                            title={title}
                          >
                            {header.isPlaceholder ? null : header.column.columnDef.enableSorting ===
                              true ? (
                              <button
                                className="inline-flex h-8 max-w-full items-center gap-1.5 hover:text-foreground"
                                onClick={header.column.getToggleSortingHandler()}
                                type="button"
                              >
                                <span className="truncate">
                                  {flexRender(header.column.columnDef.header, header.getContext())}
                                </span>
                                {sorted === "asc" ? (
                                  <ArrowUp className="size-3.5 shrink-0" />
                                ) : sorted === "desc" ? (
                                  <ArrowDown className="size-3.5 shrink-0" />
                                ) : (
                                  <ArrowUpDown className="size-3.5 shrink-0 opacity-60" />
                                )}
                              </button>
                            ) : (
                              flexRender(header.column.columnDef.header, header.getContext())
                            )}
                          </div>
                        </TableHead>
                      )
                    })}
                  </TableRow>
                ))}
              </TableHeader>
              <TableBody>
                {loading
                  ? Array.from({ length: loadingRows }, (_, index) => (
                      <TableRow key={index} aria-hidden className="h-12">
                        {table.getVisibleLeafColumns().map((column) => {
                          const columnLayout = declaredLayout(column.id)
                          return (
                            <TableCell
                              key={column.id}
                              className={cn(
                                alignClasses[columnLayout.align ?? "start"],
                                columnLayout.hiddenBelow && hiddenClasses[columnLayout.hiddenBelow]
                              )}
                              style={{ minWidth: columnLayout.minWidth, width: columnLayout.width }}
                            >
                              <Skeleton
                                className="h-4 w-3/4"
                                style={{ maxWidth: columnLayout.contentMaxWidth }}
                              />
                            </TableCell>
                          )
                        })}
                      </TableRow>
                    ))
                  : table.getRowModel().rows.map((row) => {
                      const href = rowHref?.(row.original)
                      const canActivate = onRowActivate && (rowCanActivate?.(row.original) ?? true)
                      const ariaLabel = rowAriaLabel?.(row.original) ?? `Open row ${row.id}`
                      const renderedRow = href ? (
                        <RoutedTableRow
                          aria-label={ariaLabel}
                          className="group"
                          data-state={row.getIsSelected() && "selected"}
                          href={href}
                          key={row.id}
                        >
                          {cell(row)}
                        </RoutedTableRow>
                      ) : (
                        <TableRow
                          aria-label={canActivate ? ariaLabel : undefined}
                          className={cn(
                            "group",
                            canActivate &&
                              "cursor-pointer focus-visible:ring-2 focus-visible:ring-inset"
                          )}
                          data-state={row.getIsSelected() && "selected"}
                          key={row.id}
                          onClick={canActivate ? () => onRowActivate(row.original) : undefined}
                          onKeyDown={(event) => {
                            if (!canActivate || event.target !== event.currentTarget) return
                            if (event.key !== "Enter" && event.key !== " ") return
                            event.preventDefault()
                            onRowActivate(row.original)
                          }}
                          role={canActivate ? "button" : undefined}
                          tabIndex={canActivate ? 0 : undefined}
                        >
                          {cell(row)}
                        </TableRow>
                      )
                      const subRow = renderSubRow?.(row.original)

                      return (
                        <Fragment key={row.id}>
                          {renderedRow}
                          {subRow ? (
                            <TableRow>
                              <TableCell
                                className={cn(
                                  "bg-muted/20 px-4 py-4 whitespace-normal",
                                  subRowClassName
                                )}
                                colSpan={row.getVisibleCells().length}
                              >
                                {subRow}
                              </TableCell>
                            </TableRow>
                          ) : null}
                        </Fragment>
                      )
                    })}
              </TableBody>
            </table>
          </div>
          {pagination}
        </div>
      )}
    </Subscribe>
  )
}
