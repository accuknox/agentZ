import type { Route } from "next"
import Link from "next/link"
import { Fragment, type ComponentProps, type ReactNode } from "react"
import {
  FileQuestionMark,
  FolderSearch,
  Inbox,
  LoaderCircle,
  Trash2,
  Info,
  ShieldQuestion,
  type LucideIcon,
} from "lucide-react"
import { InlineArrow } from "@/components/inline-arrow"
import { StateIllustration } from "@/components/state-illustration"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { RequestError } from "@/components/request-error"
import { cn } from "@/lib/utils"

export type AdministrationPageScope =
  | { kind: "organization"; organizationName: string }
  | { kind: "workspace"; organizationName: string; workspaceName: string }

export function AdministrationLayout({ children }: { children: ReactNode }) {
  return (
    <div className="@container flex min-h-0 min-w-0 flex-1 flex-col [&_[data-slot=table-head]]:h-8 [&_[data-slot=table-head]]:px-4 [&_[data-slot=table-head]]:align-middle [&_[data-slot=table]]:w-full">
      {children}
    </div>
  )
}

/** The sidebar trigger's glyph sits on the body gutter, so every header shares the body's edge. */
function PageHeaderFrame({
  actions,
  breadcrumb,
  heading,
  tabs,
}: {
  actions?: ReactNode
  breadcrumb?: ReactNode
  heading: ReactNode
  tabs?: ReactNode
}) {
  return (
    <header className="flex min-w-0 flex-col gap-3 px-4 pt-4 md:px-6 md:pt-6">
      {breadcrumb ? (
        <div className="flex min-w-0 items-center gap-2">
          <SidebarTrigger className="-ml-1.5 shrink-0" />
          {breadcrumb}
        </div>
      ) : null}
      <div className="flex min-w-0 gap-1">
        {breadcrumb ? null : <SidebarTrigger className="mt-0.5 -ml-1.5 shrink-0" />}
        <div className="flex min-w-0 flex-1 flex-col gap-3 @xl:flex-row @xl:items-start @xl:justify-between">
          <div className="max-w-full min-w-0">{heading}</div>
          {actions ? (
            <div className="flex max-w-full shrink-0 flex-wrap items-center gap-2 empty:hidden">
              {actions}
            </div>
          ) : null}
        </div>
      </div>
      {tabs}
    </header>
  )
}

export function AdministrationPageHeader<T extends string>({
  actions,
  crumb,
  description,
  leading,
  meta,
  parents,
  scope,
  tabs,
  title,
}: {
  actions?: ReactNode
  /** Replaces the breadcrumb's last item, which names the page by its title. */
  crumb?: ReactNode
  description?: ReactNode
  leading?: ReactNode
  /** A line of small facts under the description, such as when something last ran. */
  meta?: ReactNode
  /** Pages above this one, broadest first. Phones drop the broadest when there are several. */
  parents?: { href: Route<T>; label: string }[]
  scope?: AdministrationPageScope
  tabs?: ReactNode
  title: string
}) {
  return (
    <PageHeaderFrame
      actions={actions}
      breadcrumb={
        parents ? (
          <Breadcrumb className="min-w-0">
            <BreadcrumbList className="flex-nowrap">
              {parents.map(({ href, label }, index) => {
                const phoneHidden = index === 0 && parents.length > 1
                const last = index === parents.length - 1
                return (
                  <Fragment key={href}>
                    <BreadcrumbItem
                      className={cn(phoneHidden && "hidden sm:inline-flex", last && "min-w-0")}
                    >
                      <BreadcrumbLink asChild className={cn(last && "truncate")}>
                        <Link href={href}>{label}</Link>
                      </BreadcrumbLink>
                    </BreadcrumbItem>
                    <BreadcrumbSeparator className={cn(phoneHidden && "hidden sm:block")} />
                  </Fragment>
                )
              })}
              {crumb ?? (
                <BreadcrumbItem className="min-w-0">
                  <BreadcrumbPage className="truncate">{title}</BreadcrumbPage>
                </BreadcrumbItem>
              )}
            </BreadcrumbList>
          </Breadcrumb>
        ) : undefined
      }
      heading={
        <>
          <div className="flex items-center gap-2">
            {leading}
            <h1
              className="line-clamp-2 text-2xl font-semibold tracking-normal wrap-break-word"
              title={title}
            >
              {title}
            </h1>
          </div>
          {description ? <p className="mt-1 text-sm text-muted-foreground">{description}</p> : null}
          {meta ? (
            <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">{meta}</div>
          ) : null}
          {scope ? (
            <Badge className="mt-1.5 flex max-w-full font-normal" variant="secondary">
              <span className="shrink-0">
                {scope.kind === "organization" ? "Organization" : "Workspace"}
              </span>
              <span aria-hidden="true">·</span>
              <span className="truncate">
                {scope.kind === "organization" ? scope.organizationName : scope.workspaceName}
              </span>
            </Badge>
          ) : null}
        </>
      }
      tabs={tabs}
    />
  )
}

/** Holds AdministrationPageHeader's geometry while its title, description or scope is unknown. */
export function AdministrationPageHeaderSkeleton({
  actions,
  breadcrumb = false,
  description = false,
  meta = false,
  scope = false,
  tabs,
  title,
}: {
  actions?: ReactNode
  breadcrumb?: boolean
  description?: boolean
  meta?: ReactNode
  scope?: boolean
  tabs?: ReactNode
  title?: string
}) {
  return (
    <PageHeaderFrame
      actions={actions}
      breadcrumb={breadcrumb ? <Skeleton className="h-4 w-48 max-w-full" /> : undefined}
      heading={
        <>
          {title ? (
            <h1 className="line-clamp-2 text-2xl font-semibold tracking-normal wrap-break-word">
              {title}
            </h1>
          ) : (
            <div className="flex h-8 items-center">
              <Skeleton className="h-6 w-48 max-w-full" />
            </div>
          )}
          {description ? (
            <div className="mt-1 flex h-5 items-center">
              <Skeleton className="h-3.5 w-72 max-w-full" />
            </div>
          ) : null}
          {meta ? (
            <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1">
              {meta === true ? <Skeleton className="my-0.5 h-3 w-40 max-w-full" /> : meta}
            </div>
          ) : null}
          {scope ? <Skeleton className="mt-1.5 h-5 w-40 max-w-full rounded-4xl" /> : null}
        </>
      }
      tabs={tabs}
    />
  )
}

type AccessSource = "Direct Role" | "Team Role" | "Ownership" | "Direct Share" | "Team Share"

export function AccessSourceChip({ source }: { source: AccessSource }) {
  return <span className="text-muted-foreground">{source}</span>
}

export function AccessPath({ via, target }: { via?: string; target: string }) {
  return (
    <>
      User{" "}
      {via !== undefined && (
        <>
          <InlineArrow /> {via}{" "}
        </>
      )}
      <InlineArrow /> {target}
    </>
  )
}

type AdministrationStateKind =
  "empty" | "welcome" | "provisioning" | "deleting" | "failed" | "forbidden" | "not-found"

function WelcomeEmblem({ icon: Icon }: { icon: LucideIcon }) {
  return (
    <div aria-hidden="true" className="relative grid h-16 w-28 place-items-center">
      <div className="absolute size-12 -translate-x-4.5 translate-y-0.5 -rotate-12 rounded-xl bg-muted/70 ring-1 ring-border/70" />
      <div className="absolute size-12 translate-x-4.5 translate-y-0.5 rotate-12 rounded-xl bg-muted/70 ring-1 ring-border/70" />
      <div className="relative grid size-14 place-items-center rounded-xl bg-background shadow-xs ring-1 ring-border dark:bg-card">
        <Icon className="size-6 stroke-[1.5] text-foreground/80" />
      </div>
    </div>
  )
}

export function AdministrationState({
  actions,
  description,
  icon = Inbox,
  kind,
  title,
}: {
  actions?: ReactNode
  description?: string
  /** The resource's own glyph, shown by the welcome state. */
  icon?: LucideIcon
  kind: AdministrationStateKind
  title?: string
}) {
  if (kind === "failed") {
    return (
      <RequestError title={title ?? "This section needs a little help"} description={description} />
    )
  }

  let content: { icon: ReactNode; title: string }
  switch (kind) {
    case "provisioning":
      content = {
        icon: <LoaderCircle aria-hidden="true" className="motion-safe:animate-spin" />,
        title: "Provisioning in progress",
      }
      break
    case "deleting":
      content = {
        icon: <Trash2 aria-hidden="true" />,
        title: "Deletion in progress",
      }
      break
    case "forbidden":
      content = {
        icon: <StateIllustration icon={ShieldQuestion} />,
        title: "Access denied",
      }
      break
    case "not-found":
      content = {
        icon: <StateIllustration icon={FileQuestionMark} badge="?" />,
        title: "Page not found",
      }
      break
    default:
      content = {
        icon:
          kind === "welcome" ? <WelcomeEmblem icon={icon} /> : <FolderSearch aria-hidden="true" />,
        title: "No results",
      }
  }

  const pending = kind === "provisioning" || kind === "deleting"
  const urgent = kind === "forbidden"
  const illustrated = kind === "forbidden" || kind === "not-found"
  const welcoming = kind === "welcome"
  const stateTitle = title ?? content.title

  return (
    <Empty
      aria-live={pending ? "polite" : urgent ? "assertive" : undefined}
      className={
        illustrated
          ? "min-h-80 gap-5 rounded-none border-0 py-10"
          : welcoming
            ? "mx-3 min-h-80 w-auto flex-none border-2 border-dashed border-primary py-12 sm:min-h-96 md:mx-6"
            : "min-h-48 rounded-none border-0"
      }
      role={pending ? "status" : urgent ? "alert" : undefined}
    >
      <EmptyHeader className={illustrated ? "max-w-md gap-3" : undefined}>
        <EmptyMedia className={illustrated ? "mb-1" : welcoming ? "mb-3" : undefined}>
          {content.icon}
        </EmptyMedia>
        {stateTitle ? (
          <EmptyTitle className="text-base font-semibold">
            <h2>{stateTitle}</h2>
          </EmptyTitle>
        ) : null}
        {description ? <EmptyDescription>{description}</EmptyDescription> : null}
      </EmptyHeader>
      {actions ? (
        <EmptyContent className={welcoming ? "mt-1" : undefined}>{actions}</EmptyContent>
      ) : null}
    </Empty>
  )
}

/** Holds a page while its scope resolves. Pass the header facts already known to the route. */
export function AdministrationLoadingState({ scope, title }: { scope?: boolean; title?: string }) {
  return (
    <div aria-label="Loading page" className="flex min-w-0 flex-1 flex-col gap-6" role="status">
      <AdministrationPageHeaderSkeleton scope={scope} title={title} />
      <div aria-hidden="true" className="divide-y border-b">
        <div className="flex h-8 items-center px-4">
          <Skeleton className="h-3 w-24" />
        </div>
        {Array.from({ length: 6 }, (_, index) => (
          <div className="flex h-12 items-center px-4" key={index}>
            <Skeleton className="h-4 w-1/3 max-w-64" />
          </div>
        ))}
      </div>
    </div>
  )
}

export function EffectiveAccessFrame({ canvas, table }: { canvas: ReactNode; table: ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <section className="min-w-0 space-y-3">
        <div className="px-4 md:px-6">
          <h2 className="text-lg font-medium">Effective access</h2>
        </div>
        <div className="grid min-h-96 min-w-0">
          <div className="min-h-80 min-w-0 overflow-hidden bg-muted/20">{canvas}</div>
        </div>
      </section>
      {table}
    </div>
  )
}

type ImpactReviewItem = {
  id: string
  label: string
  detail?: string
  group?: string
  href?: ComponentProps<typeof Link>["href"]
  severity?: "critical" | "warning" | "info"
}

const severityClasses = {
  critical: "text-destructive",
  warning: "text-warning-foreground",
  info: "text-muted-foreground",
} as const

export function ImpactReviewFrame({
  description,
  items,
  title,
}: {
  description: string
  items: readonly ImpactReviewItem[]
  title: string
}) {
  const groups = Map.groupBy(items, (item) => item.group ?? "Impact")

  return (
    <section className="space-y-4">
      <div className="flex items-start justify-between gap-4 px-4 md:px-6">
        <div>
          <h2 className="text-lg font-medium">{title}</h2>
          <p className="text-sm text-muted-foreground">{description}</p>
        </div>
        <span className="shrink-0 text-sm text-muted-foreground tabular-nums">
          {items.length} affected
        </span>
      </div>
      <div className="px-4 md:px-6">
        {items.length ? (
          <div className="grid gap-5">
            {[...groups].map(([group, groupItems]) => (
              <section aria-labelledby={`impact-${group}`} className="grid gap-2" key={group}>
                <h3 className="text-xs font-medium text-muted-foreground" id={`impact-${group}`}>
                  {group}
                </h3>
                <ul className="flex flex-col gap-3">
                  {groupItems.map((item) => (
                    <li key={item.id}>
                      <div className="flex min-w-0 items-start justify-between gap-3">
                        <div className="flex min-w-0 flex-col gap-1">
                          {item.href ? (
                            <Link
                              className="font-medium break-words underline-offset-4 hover:underline"
                              href={item.href}
                            >
                              {item.label}
                            </Link>
                          ) : (
                            <span className="font-medium break-words">{item.label}</span>
                          )}
                          {item.detail ? (
                            <span className="text-sm break-words text-muted-foreground">
                              {item.detail}
                            </span>
                          ) : null}
                        </div>
                        {item.severity ? (
                          <span className={cn("text-sm", severityClasses[item.severity])}>
                            {item.severity}
                          </span>
                        ) : null}
                      </div>
                    </li>
                  ))}
                </ul>
              </section>
            ))}
          </div>
        ) : (
          <Alert variant="info">
            <Info aria-hidden="true" />
            <AlertTitle>No dependent changes</AlertTitle>
            <AlertDescription>
              This action does not change any dependent resources.
            </AlertDescription>
          </Alert>
        )}
      </div>
    </section>
  )
}
