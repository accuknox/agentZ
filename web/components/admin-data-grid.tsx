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
import Link from "next/link"
import { Fragment, useId, useLayoutEffect, useRef, useState, type ReactNode } from "react"
import { RoutedTableRow, rowClickBlocked } from "@/components/routed-table-row"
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
  align?: "start" | "end"
  /** Hides the column while the grid is narrower than this container size, which must hold the
   * minWidth of every column still shown at it. */
  hiddenBelow?: ContainerSize
  /** While hidden, the column's value shows as a second line of the first always-shown cell. */
  fold?: true
  /** The cell's own content takes two lines, such as a name over an email. */
  lines?: 2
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
export function whileHidden(column: AdminColumnLayout & { fold: true }) {
  return column.hiddenBelow ? shownClasses[column.hiddenBelow] : "hidden"
}

const alignClasses = {
  start: "text-left",
  end: "text-right",
} as const

const sortOrders = { asc: "ascending", desc: "descending" } as const
const sortIcons = { asc: ArrowUp, desc: ArrowDown } as const

function columnCellProps({ align = "start", hiddenBelow, minWidth, width }: AdminColumnLayout) {
  return {
    className: cn(alignClasses[align], hiddenBelow && hiddenClasses[hiddenBelow]),
    style: { minWidth, width },
  }
}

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

  const rowIdPrefix = useId()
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
  }, [loading, rows])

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
  const cell = (
    row: Row<AdminTableFeatures, T>,
    open?: { href: Route } | { activate: () => void }
  ) => {
    const cells = row.getVisibleCells()
    const primary = cells.find((item) => !declaredLayout(item.column.id).hiddenBelow)
    const label = rowAriaLabel?.(row.original)
    const contentId = `${rowIdPrefix}-${row.id}`
    const overlay = {
      "aria-label": label,
      "aria-labelledby": label ? undefined : contentId,
      className:
        "absolute inset-0 outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset",
    }
    return cells.map((item) => {
      const columnLayout = declaredLayout(item.column.id)
      const content = flexRender(item.column.columnDef.cell, item.getContext())
      const cellProps = columnCellProps(columnLayout)
      const primaryOpen = item === primary ? open : undefined

      return (
        <TableCell
          key={item.id}
          className={cn(cellProps.className, primaryOpen && "relative")}
          style={cellProps.style}
        >
          {/* Sits beneath the content so cell controls stay usable; the row handles content clicks. */}
          {primaryOpen && "href" in primaryOpen ? (
            <Link {...overlay} href={primaryOpen.href} />
          ) : null}
          {primaryOpen && "activate" in primaryOpen ? (
            <button {...overlay} onClick={primaryOpen.activate} type="button" />
          ) : null}
          {columnLayout.width === undefined ? (
            // A minmax(0, 1fr) track has no min-content width, so the column can shrink to minWidth.
            <div
              className={cn("grid grid-cols-1", primaryOpen && "relative")}
              style={{ maxWidth: columnLayout.contentMaxWidth }}
            >
              <div
                className="overflow-x-clip text-ellipsis"
                id={primaryOpen ? contentId : undefined}
              >
                {content}
              </div>
            </div>
          ) : (
            <div
              className={cn("min-w-0", primaryOpen && "relative")}
              id={primaryOpen ? contentId : undefined}
              style={{ maxWidth: columnLayout.contentMaxWidth }}
            >
              {content}
            </div>
          )}
        </TableCell>
      )
    })
  }

  const skeletonRows = () => {
    const columns = table
      .getVisibleLeafColumns()
      .map((column) => ({ id: column.id, ...declaredLayout(column.id) }))
    const foldHost = columns.find((column) => !column.hiddenBelow)
    const foldedClassName = Object.entries(shownClasses).findLast(([size]) =>
      columns.some((column) => column.fold && column.hiddenBelow === size)
    )?.[1]
    return Array.from({ length: loadingRows }, (_, index) => (
      <TableRow key={index} aria-hidden className="h-12">
        {columns.map((column) => {
          const style = { maxWidth: column.contentMaxWidth }
          const align = column.align === "end" && "ml-auto"
          return (
            <TableCell key={column.id} {...columnCellProps(column)}>
              {column.id === "select" ? (
                <Skeleton className="size-4 rounded-xs" />
              ) : column.id === "actions" ? (
                <Skeleton className="ml-auto size-8 rounded-lg" />
              ) : (
                <div className="flex flex-col gap-2">
                  <Skeleton className={cn("h-4 w-3/4", align)} style={style} />
                  {column.lines === 2 ? (
                    <Skeleton className={cn("h-3 w-1/2", align)} style={style} />
                  ) : null}
                  {column === foldHost && foldedClassName ? (
                    <Skeleton className={cn("h-3 w-1/2", align, foldedClassName)} style={style} />
                  ) : null}
                </div>
              )}
            </TableCell>
          )
        })}
      </TableRow>
    ))
  }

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
                      const { columnDef } = header.column
                      const title =
                        typeof columnDef.header === "string" ? columnDef.header : undefined
                      const sorted = header.column.getIsSorted()
                      const SortIcon = sorted ? sortIcons[sorted] : ArrowUpDown
                      const content = header.isPlaceholder
                        ? null
                        : flexRender(columnDef.header, header.getContext())

                      return (
                        <TableHead
                          aria-sort={sorted ? sortOrders[sorted] : undefined}
                          key={header.id}
                          {...columnCellProps(declaredLayout(header.column.id))}
                        >
                          <div
                            className="max-w-full min-w-0 overflow-hidden text-ellipsis whitespace-nowrap"
                            title={title}
                          >
                            {!header.isPlaceholder && columnDef.enableSorting === true ? (
                              <button
                                className="inline-flex h-7 max-w-full items-center gap-1.5 hover:text-foreground"
                                onClick={header.column.getToggleSortingHandler()}
                                type="button"
                              >
                                <span className="truncate">{content}</span>
                                <SortIcon
                                  className={cn("size-3.5 shrink-0", !sorted && "opacity-60")}
                                />
                              </button>
                            ) : (
                              content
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
                  ? skeletonRows()
                  : table.getRowModel().rows.map((row) => {
                      const href = rowHref?.(row.original)
                      const canActivate = onRowActivate && (rowCanActivate?.(row.original) ?? true)
                      const renderedRow = href ? (
                        <RoutedTableRow
                          className="group"
                          data-state={row.getIsSelected() && "selected"}
                          href={href}
                        >
                          {cell(row, { href })}
                        </RoutedTableRow>
                      ) : (
                        <TableRow
                          className={cn("group", canActivate && "cursor-pointer")}
                          data-state={row.getIsSelected() && "selected"}
                          onClick={
                            canActivate
                              ? (event) => {
                                  if (rowClickBlocked(event.target, event.currentTarget)) return
                                  onRowActivate(row.original)
                                }
                              : undefined
                          }
                        >
                          {cell(
                            row,
                            canActivate
                              ? { activate: () => onRowActivate(row.original) }
                              : undefined
                          )}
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
