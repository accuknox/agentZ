"use client"

import * as React from "react"
import { queryOptions, useQuery } from "@tanstack/react-query"
import {
  type LucideIcon,
  Box,
  CircleAlert,
  Check,
  ChevronLeft,
  ChevronRight,
  Code,
  Globe,
  FileBadge,
  PackagePlus,
  Search,
  User,
  X,
} from "lucide-react"

import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from "@/components/ui/accordion"
import { Button } from "@/components/ui/button"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { Spinner } from "@/components/ui/spinner"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import type { NixPackage, SearchNixPackagesResponse } from "@/data/nixpkgs"
import { zSandbox } from "@/lib/gateway/client/zod.gen"
import { useDebouncedValue } from "@/hooks/use-debounced-value"
import { defaultSandboxPackageSet } from "./defaults"
import { cn } from "@/lib/utils"

const minQueryLength = 2
const pageSize = 8
const searchDelayMs = 150
const packageSearchStaleMs = 5 * 60 * 1000
const emptyPackages: NixPackage[] = []
const packageName = zSandbox.shape.packages.element

type PackageFilter = "all" | "installed" | "not-installed" | "selected"

const emptyFilterMessages = {
  installed: "No packages installed.",
  "not-installed": "No packages selected that are not already installed.",
  selected: "No packages selected.",
} satisfies Record<Exclude<PackageFilter, "all">, string>

type PackageRow = {
  attrName: string
  pkg?: NixPackage
}

const nixPackagesQueryOptions = (query: string) =>
  queryOptions({
    queryKey: ["nix-packages", query],
    queryFn: async ({ signal }): Promise<SearchNixPackagesResponse> => {
      const response = await fetch(`/api/nix-packages?${new URLSearchParams({ q: query })}`, {
        signal,
      })
      if (!response.ok) throw new Error("Package search unavailable.")
      return response.json()
    },
    staleTime: packageSearchStaleMs,
    enabled: query.length >= minQueryLength,
  })

function maintainerLabel(pkg: NixPackage) {
  return pkg.package_maintainers
    .map((m) => m.name ?? m.github ?? m.email)
    .filter(Boolean)
    .join(", ")
}

function licenseLabel(pkg: NixPackage) {
  return pkg.package_license
    .map((license) => license.fullName)
    .filter(Boolean)
    .join(", ")
}

function PackageDetail({
  children,
  icon: Icon,
  label,
}: {
  children: React.ReactNode
  icon: LucideIcon
  label: string
}) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <dt className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
        <Icon className="size-3.5" />
        {label}
      </dt>
      <dd className="min-w-0 text-sm text-foreground">{children}</dd>
    </div>
  )
}

function PackageMeta({ children, icon: Icon }: { children: React.ReactNode; icon: LucideIcon }) {
  return (
    <span className="flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground">
      <Icon className="size-3.5 shrink-0" />
      <span className="truncate">{children}</span>
    </span>
  )
}

function PackageAction({
  attrName,
  isSelected,
  isRequired,
  label,
  onToggle,
}: {
  attrName: string
  isSelected: boolean
  isRequired: boolean
  label: string
  onToggle: (attrName: string) => void
}) {
  return (
    <Button
      type="button"
      variant={isSelected ? "secondary" : "outline"}
      size="sm"
      className="h-8 shrink-0"
      aria-label={
        isRequired ? `${label} is required` : isSelected ? `Remove ${label}` : `Add ${label}`
      }
      disabled={isRequired}
      onClick={(event) => {
        event.stopPropagation()
        onToggle(attrName)
      }}
    >
      {isSelected ? <Check data-icon="inline-start" /> : <PackagePlus data-icon="inline-start" />}
      {isRequired ? "Required" : isSelected ? "Selected" : "Select"}
    </Button>
  )
}

function PackageResult({
  isSelected,
  onToggle,
  row,
}: {
  isSelected: boolean
  onToggle: (attrName: string) => void
  row: PackageRow
}) {
  const { pkg, attrName } = row
  const label = pkg?.package_attr_name ?? attrName
  const pname = pkg?.package_pname && pkg.package_pname !== label ? pkg.package_pname : ""
  const maintainer = pkg ? maintainerLabel(pkg) : ""
  const licenses = pkg ? licenseLabel(pkg) : ""
  const hasDetails =
    pkg != null &&
    (pkg.package_homepage.length > 0 || licenses.length > 0 || pkg.package_programs.length > 0)
  const isRequired = defaultSandboxPackageSet.has(attrName)

  return (
    <AccordionItem
      value={attrName}
      className={cn(
        "group/package-row px-4 data-[state=open]:bg-muted/20",
        isSelected && "bg-muted/30"
      )}
    >
      <div className="grid min-w-0 grid-cols-1 gap-3 py-3 sm:grid-cols-[minmax(0,1fr)_auto]">
        <div className="flex min-w-0 flex-col gap-1.5 text-left">
          <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
            <AccordionTrigger className="w-fit max-w-full flex-none justify-start rounded-none p-0 hover:no-underline **:data-[slot=accordion-trigger-icon]:hidden">
              <span className="truncate font-mono text-base font-semibold transition-colors hover:text-primary hover:underline">
                {label}
              </span>
            </AccordionTrigger>
            {pkg?.package_pversion ? (
              <span className="font-mono text-xs text-muted-foreground">
                v{pkg.package_pversion}
              </span>
            ) : null}
            {isRequired ? (
              <span className="rounded bg-muted px-2 py-0.5 text-xs font-medium text-muted-foreground">
                Required
              </span>
            ) : null}
          </div>
          {pkg?.package_description ? (
            <p className="line-clamp-1 text-sm font-normal text-foreground">
              {pkg.package_description}
            </p>
          ) : null}
          {!pkg ? (
            <p className="line-clamp-1 text-sm font-normal text-foreground">
              We have not loaded package details.
            </p>
          ) : null}
          <div className="flex min-w-0 flex-wrap gap-x-4 gap-y-1">
            {maintainer ? <PackageMeta icon={User}>{maintainer}</PackageMeta> : null}
            {pname ? (
              <PackageMeta icon={Box}>
                <span className="font-mono">{pname}</span>
              </PackageMeta>
            ) : null}
          </div>
        </div>
        <div className="flex justify-start sm:justify-end">
          <PackageAction
            attrName={attrName}
            isSelected={isSelected}
            isRequired={isRequired}
            label={label}
            onToggle={onToggle}
          />
        </div>
      </div>
      <AccordionContent className="pt-4 pb-4">
        {!pkg ? (
          <p className="text-sm text-muted-foreground">
            Search for this package to load package details.
          </p>
        ) : hasDetails ? (
          <dl className="grid gap-3 sm:grid-cols-3">
            {pkg.package_homepage.length > 0 ? (
              <PackageDetail icon={Globe} label="Homepage">
                <div className="flex min-w-0 flex-col gap-1">
                  {pkg.package_homepage.map((href) => (
                    <a
                      key={href}
                      href={href}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="truncate text-muted-foreground hover:text-foreground"
                    >
                      {href}
                    </a>
                  ))}
                </div>
              </PackageDetail>
            ) : null}
            {licenses ? (
              <PackageDetail icon={FileBadge} label="License">
                {licenses}
              </PackageDetail>
            ) : null}
            {pkg.package_programs.length > 0 ? (
              <PackageDetail icon={Code} label="Programs">
                <span className="font-mono">{pkg.package_programs.join(", ")}</span>
              </PackageDetail>
            ) : null}
          </dl>
        ) : (
          <p className="text-sm text-muted-foreground">No package details available.</p>
        )}
      </AccordionContent>
    </AccordionItem>
  )
}

export function PackageSearch({
  installed,
  onSelectedChangeAction,
  selected,
}: {
  installed: string[]
  onSelectedChangeAction: (packages: string[]) => void
  selected: string[]
}) {
  const [query, setQuery] = React.useState("")
  const [filter, setFilter] = React.useState<PackageFilter>("all")
  const [page, setPage] = React.useState(0)
  const debounced = useDebouncedValue(query.trim(), searchDelayMs)
  const installedSet = React.useMemo(() => new Set(installed), [installed])
  const selectedSet = React.useMemo(() => new Set(selected), [selected])

  const { data, isError, isFetching } = useQuery(nixPackagesQueryOptions(debounced))
  const searchError = data?.error?.message ?? (isError ? "Package search failed." : undefined)
  const exactPackage =
    searchError && packageName.safeParse(debounced).success ? debounced : undefined

  const packages = data?.packages ?? emptyPackages
  const packageByAttrName = React.useMemo(
    () => new Map(packages.map((pkg) => [pkg.package_attr_name, pkg])),
    [packages]
  )
  const rows = React.useMemo(() => {
    switch (filter) {
      case "installed":
        return installed.map((attrName) => ({
          attrName,
          pkg: packageByAttrName.get(attrName),
        }))
      case "not-installed":
        return selected
          .filter((attrName) => !installedSet.has(attrName))
          .map((attrName) => ({
            attrName,
            pkg: packageByAttrName.get(attrName),
          }))
      case "selected":
        return selected.map((attrName) => ({
          attrName,
          pkg: packageByAttrName.get(attrName),
        }))
      case "all":
        if (exactPackage) return [{ attrName: exactPackage }]
        return packages.map((pkg) => ({
          attrName: pkg.package_attr_name,
          pkg,
        }))
    }
  }, [exactPackage, filter, installed, installedSet, packageByAttrName, packages, selected])
  const searchDependent = filter === "all"
  const pageCount = Math.max(1, Math.ceil(rows.length / pageSize))
  const currentPage = Math.min(page, pageCount - 1)
  const pagedRows = rows.slice(currentPage * pageSize, (currentPage + 1) * pageSize)
  const pageStart = rows.length === 0 ? 0 : currentPage * pageSize + 1
  const pageEnd = Math.min(rows.length, (currentPage + 1) * pageSize)

  const togglePackage = (attrName: string) => {
    if (defaultSandboxPackageSet.has(attrName)) {
      return
    }

    if (selectedSet.has(attrName)) {
      onSelectedChangeAction(selected.filter((pkg) => pkg !== attrName))
      return
    }

    onSelectedChangeAction([...selected, attrName])
  }

  return (
    <div className="flex min-h-0 flex-col gap-4">
      <div className="flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between">
        <div className="text-sm text-muted-foreground">{selected.length} selected</div>
        <Tabs
          className="w-full lg:w-auto"
          value={filter}
          onValueChange={(value) => {
            if (
              value === "all" ||
              value === "installed" ||
              value === "not-installed" ||
              value === "selected"
            ) {
              setFilter(value)
              setPage(0)
            }
          }}
        >
          <TabsList className="grid h-9 w-full grid-cols-4 lg:w-[31rem]">
            <TabsTrigger value="all" className="min-w-0 px-1.5 text-xs sm:px-4 sm:text-sm">
              All
            </TabsTrigger>
            <TabsTrigger value="installed" className="min-w-0 px-1.5 text-xs sm:px-4 sm:text-sm">
              Installed
            </TabsTrigger>
            <TabsTrigger
              value="not-installed"
              className="min-w-0 px-1.5 text-xs sm:px-4 sm:text-sm"
            >
              Not Installed
            </TabsTrigger>
            <TabsTrigger value="selected" className="min-w-0 px-1.5 text-xs sm:px-4 sm:text-sm">
              Selected
            </TabsTrigger>
          </TabsList>
        </Tabs>
      </div>

      <InputGroup className="h-9">
        <InputGroupAddon>
          <Search />
        </InputGroupAddon>
        <InputGroupInput
          value={query}
          onChange={(event) => {
            setQuery(event.target.value)
            setPage(0)
          }}
          onKeyDown={(event) => {
            if (event.key === "Enter") {
              event.preventDefault()
            }
          }}
          autoFocus
          placeholder="Search packages..."
          autoComplete="off"
        />
        {query ? (
          <InputGroupAddon align="inline-end">
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="size-6"
              aria-label="Clear package search"
              onClick={() => {
                setQuery("")
                setPage(0)
              }}
            >
              <X />
            </Button>
          </InputGroupAddon>
        ) : null}
      </InputGroup>

      {searchDependent && isFetching && packages.length === 0 ? (
        <div className="flex items-center justify-center gap-2 rounded border py-10 text-sm text-muted-foreground">
          <Spinner />
          Searching...
        </div>
      ) : null}
      {searchDependent && searchError ? (
        <Alert>
          <CircleAlert aria-hidden="true" />
          <AlertDescription>
            {searchError} You can still add a package by its exact nixpkgs attribute name, such as
            python3Packages.requests. The sandbox build checks that it exists.
          </AlertDescription>
        </Alert>
      ) : null}
      {searchDependent && !isFetching && debounced.length < minQueryLength ? (
        <div className="rounded border py-10 text-center text-sm text-muted-foreground">
          Search across 100K packages.
        </div>
      ) : null}
      {searchDependent &&
      !isFetching &&
      debounced.length >= minQueryLength &&
      rows.length === 0 &&
      !searchError ? (
        <div className="rounded border py-10 text-center text-sm text-muted-foreground">
          No packages found.
        </div>
      ) : null}
      {filter !== "all" && rows.length === 0 ? (
        <div className="rounded border py-10 text-center text-sm text-muted-foreground">
          {emptyFilterMessages[filter]}
        </div>
      ) : null}

      {rows.length > 0 ? (
        <div className="flex flex-col gap-4">
          <Accordion type="multiple" className="overflow-hidden rounded border">
            {pagedRows.map((row) => (
              <PackageResult
                key={row.attrName}
                row={row}
                isSelected={selectedSet.has(row.attrName)}
                onToggle={togglePackage}
              />
            ))}
          </Accordion>
          <div className="flex flex-col gap-3 px-1 text-sm text-muted-foreground sm:flex-row sm:items-center sm:justify-between">
            <span>
              {pageStart}-{pageEnd} of {rows.length}
            </span>
            <div className="flex items-center gap-2">
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => setPage((value) => Math.max(0, value - 1))}
                disabled={currentPage === 0}
              >
                <ChevronLeft data-icon="inline-start" />
                Previous
              </Button>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => setPage((value) => Math.min(pageCount - 1, value + 1))}
                disabled={currentPage >= pageCount - 1}
              >
                Next
                <ChevronRight data-icon="inline-end" />
              </Button>
            </div>
          </div>
        </div>
      ) : null}
    </div>
  )
}
