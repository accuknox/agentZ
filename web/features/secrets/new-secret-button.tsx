"use client"
import type { SaveLoginInput, StartOAuthSecretAction } from "@/features/secrets/actions"
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import dynamic from "next/dynamic"

import * as React from "react"
import { ChevronDown, FileKey2, Globe, KeyRound } from "lucide-react"
import { FeatureButton, useUnsupported } from "@/components/cluster-features"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { cn } from "@/lib/utils"
import type { PutSecretFormAction, PutSecretFormState } from "@/data/types"
import type { GatewayScope } from "@/lib/gateway/call"
import type { SecretSealing } from "./sealing"
const OAuthSecretSheet = dynamic(() =>
  import("./oauth-secret-sheet").then((m) => m.OAuthSecretSheet)
)
const LoginSheet = dynamic(() => import("./login-sheet").then((m) => m.LoginSheet))
const SecretSheet = dynamic(() => import("./secret-sheet").then((m) => m.SecretSheet))

export function NewSecretButton({
  agentName,
  browser,
  putSecretAction,
  saveLoginAction,
  scope,
  sealing,
  startOAuthAction,
}: {
  agentName: string
  /** Website logins are only useful to an agent with a browser. */
  browser: boolean
  putSecretAction: PutSecretFormAction
  saveLoginAction: (agentName: string, input: SaveLoginInput) => Promise<PutSecretFormState>
  scope: GatewayScope
  /** Set for an agent on the organization's own cluster. */
  sealing?: SecretSealing
  startOAuthAction: StartOAuthSecretAction
}) {
  const oauthUnsupported = useUnsupported("Authorizations")
  const [menuOpen, setMenuOpen] = React.useState(false)
  const [staticOpen, setStaticOpen] = React.useState(false)
  const [oauthOpen, setOAuthOpen] = React.useState(false)
  const [loginOpen, setLoginOpen] = React.useState(false)

  return (
    <>
      <DropdownMenu open={menuOpen} onOpenChange={setMenuOpen}>
        <DropdownMenuTrigger asChild>
          <FeatureButton
            requires={["AgentSecrets", "Credentials"]}
            variant={menuOpen ? "outline-primary" : "default"}
            className="w-28 justify-between px-3"
            aria-label="Create secret"
          >
            <span>Create</span>
            <ChevronDown
              data-icon="inline-end"
              className={cn(
                "transition-transform motion-reduce:transition-none",
                menuOpen && "rotate-180"
              )}
            />
          </FeatureButton>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" sideOffset={8} className="w-48 rounded-lg p-1">
          <DropdownMenuItem
            className="gap-2 rounded-md py-1.5 pr-8 pl-2 text-sm"
            onSelect={() => setStaticOpen(true)}
          >
            <KeyRound className="size-4 text-muted-foreground" />
            <span>Static</span>
          </DropdownMenuItem>
          <DropdownMenuItem
            className="gap-2 rounded-md py-1.5 pr-8 pl-2 text-sm"
            disabled={oauthUnsupported !== undefined}
            onSelect={() => setOAuthOpen(true)}
          >
            <FileKey2 className="size-4 text-muted-foreground" />
            <span>OAuth</span>
          </DropdownMenuItem>
          {browser ? (
            <DropdownMenuItem
              className="gap-2 rounded-md py-1.5 pr-8 pl-2 text-sm"
              onSelect={() => setLoginOpen(true)}
            >
              <Globe className="size-4 text-muted-foreground" />
              <span>Website login</span>
            </DropdownMenuItem>
          ) : null}
        </DropdownMenuContent>
      </DropdownMenu>
      {loginOpen ? (
        <LoginSheet
          onClose={() => setLoginOpen(false)}
          saveAction={saveLoginAction.bind(null, agentName)}
          agentName={agentName}
          sealing={sealing}
        />
      ) : null}
      {staticOpen ? (
        <React.Suspense fallback={<SecretSheetSkeleton onOpenChange={setStaticOpen} />}>
          <SecretSheet
            agentName={agentName}
            putSecretAction={putSecretAction}
            sealing={sealing}
            open
            onOpenChangeAction={setStaticOpen}
          />
        </React.Suspense>
      ) : null}
      {oauthOpen ? (
        <React.Suspense fallback={<SecretSheetSkeleton oauth onOpenChange={setOAuthOpen} />}>
          <OAuthSecretSheet
            agentName={agentName}
            open
            onOpenChangeAction={setOAuthOpen}
            scope={scope}
            sealing={sealing}
            startOAuthAction={startOAuthAction}
          />
        </React.Suspense>
      ) : null}
    </>
  )
}

const skeletonHeights: Record<string, string> = { Value: "h-32", Hosts: "h-9" }

function SecretSheetSkeleton({
  oauth,
  onOpenChange,
}: {
  oauth?: boolean
  onOpenChange: (open: boolean) => void
}) {
  return (
    <Sheet open onOpenChange={onOpenChange}>
      <SheetContent placeholder size="half">
        <SheetHeader>
          <SheetTitle>{oauth ? "New OAuth secret" : "New secret"}</SheetTitle>
          <SheetDescription className={oauth ? "sr-only" : undefined}>
            {oauth
              ? "New OAuth secret"
              : "Create a static secret. Its value becomes write-only after you save it."}
          </SheetDescription>
        </SheetHeader>
        <div
          role="status"
          aria-label="Loading secret form"
          className="flex min-h-0 flex-1 flex-col"
        >
          <SheetBody className={oauth ? "flex flex-col gap-5" : "flex flex-col gap-4"}>
            <FieldGroup>
              {(oauth
                ? ["Catalog", "Name", "OAuth Server", "Hosts"]
                : ["Name", "Hosts", "Value"]
              ).map((label) => (
                <Field key={label}>
                  <FieldLabel required={label !== "Catalog"}>{label}</FieldLabel>
                  {label === "Hosts" ? <Skeleton className="h-10 w-full" /> : null}
                  <Skeleton className={cn("w-full rounded-lg", skeletonHeights[label] ?? "h-8")} />
                </Field>
              ))}
              {oauth ? (
                <div className="divide-y rounded-lg border">
                  <div className="px-4 py-[17px]">
                    <Skeleton className="h-5 w-40" />
                  </div>
                  <div className="px-4 py-[17px]">
                    <Skeleton className="h-5 w-20" />
                  </div>
                </div>
              ) : null}
            </FieldGroup>
          </SheetBody>
          <SheetFooter>
            <Skeleton className="h-8 w-full rounded-lg" />
          </SheetFooter>
        </div>
      </SheetContent>
    </Sheet>
  )
}
