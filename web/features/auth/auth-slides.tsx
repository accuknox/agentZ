import {
  ArrowDown,
  ArrowRight,
  ArrowUp,
  Bot,
  Check,
  CircleCheck,
  CircleX,
  Database,
  KeyRound,
  LockKeyhole,
  Megaphone,
  ShieldCheck,
  Sparkles,
  Terminal,
  Users,
} from "lucide-react"
import { InlineArrow } from "@/components/inline-arrow"
import { Anthropic } from "@/components/brand-logos/anthropic"
import { Gemini } from "@/components/brand-logos/gemini"
import { OpenAI } from "@/components/brand-logos/openai"
import type { ReactNode } from "react"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { cn } from "@/lib/utils"

export type AuthSlide = { title: string; description: string; alt: string; artwork: ReactNode }

/** Server-rendered, so slide artwork and brand logos ship no client JavaScript. */
export const authSlides: AuthSlide[] = [
  {
    title: "Configure an agent",
    description: "Choose models, tools, and skills in a reusable sandbox.",
    alt: "Connect a model provider, set up your agent's sandbox with tools and apps, then ask questions, create dashboards, and schedule workflows.",
    artwork: (
      <>
        <Card className="absolute top-[12%] left-[9%] w-[65%] -rotate-6 shadow-lg">
          <CardHeader>
            <div className="mb-3 flex h-24 items-center justify-center rounded-lg bg-chart-3/20 text-warning-foreground">
              <Bot className="size-12 stroke-1" />
              <Sparkles className="absolute top-8 right-12 size-5" />
            </div>
            <CardTitle>Agent configuration</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            {["Model connected", "Tools selected", "Sandbox ready"].map((label) => (
              <div key={label} className="flex items-center gap-2 text-xs">
                <CircleCheck className="size-4 text-success-foreground" />
                {label}
              </div>
            ))}
          </CardContent>
        </Card>
        <Card size="sm" className="absolute right-[3%] bottom-[5%] w-[58%] rotate-5 shadow-lg">
          <CardHeader>
            <CardTitle>Start a session</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <p className="rounded-lg bg-muted p-3 text-xs text-muted-foreground">
              Summarize this week&apos;s activity
            </p>
            <div className="flex items-center justify-between">
              <Badge variant="secondary">
                <Sparkles data-icon="inline-start" /> Tools available
              </Badge>
              <Button asChild size="icon-sm">
                <span>
                  <ArrowUp />
                </span>
              </Button>
            </div>
          </CardContent>
        </Card>
      </>
    ),
  },
  {
    title: "Connect model providers",
    description: "Use API keys, supported subscriptions, or custom endpoints.",
    alt: "Example OpenAI, Anthropic, and Google provider connections with an ordered fallback chain. Custom OpenAI- and Anthropic-compatible endpoints are also supported.",
    artwork: (
      <>
        <Card className="absolute top-[16%] left-[12%] w-[68%] -rotate-4 shadow-lg">
          <CardHeader>
            <CardTitle>Provider connections</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            {[
              { Logo: OpenAI, name: "OpenAI", label: "Primary" },
              { Logo: Anthropic, name: "Anthropic", label: "Fallback 1" },
              { Logo: Gemini, name: "Google Gemini", label: "Fallback 2" },
            ].map(({ Logo, name, label }) => (
              <div key={name} className="flex items-center gap-3 rounded-lg bg-muted/60 p-3">
                <Logo aria-hidden className="size-6" />
                <span className="flex-1 text-xs">{name}</span>
                <Badge variant="secondary">{label}</Badge>
              </div>
            ))}
          </CardContent>
        </Card>
        <Card size="sm" className="absolute right-[2%] bottom-[8%] w-[49%] rotate-6 shadow-lg">
          <CardHeader>
            <CardTitle className="flex items-center gap-2">
              <KeyRound className="size-4 text-warning-foreground" /> Custom endpoints
            </CardTitle>
          </CardHeader>
          <CardContent>
            <p className="text-xs text-muted-foreground">OpenAI / Anthropic compatible</p>
          </CardContent>
        </Card>
      </>
    ),
  },
  {
    title: "Workspace access",
    description: "Scope member roles to organizations and workspaces.",
    alt: "Example Marketing, Operations, and Data workspaces. Member roles control access at organization and workspace scope.",
    artwork: (
      <>
        <Card className="absolute top-[13%] left-[10%] w-[65%] -rotate-5 shadow-lg">
          <CardHeader>
            <div className="mb-3 flex h-20 items-center justify-center rounded-lg bg-chart-1/15 text-success-foreground">
              <Users className="size-10 stroke-1" />
            </div>
            <CardTitle>Workspaces by team</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            {[
              {
                icon: Megaphone,
                team: "Marketing",
                task: "Reports workspace",
                color: "bg-chart-3/20 text-warning-foreground",
              },
              {
                icon: Terminal,
                team: "Operations",
                task: "Infrastructure workspace",
                color: "bg-primary/10 text-primary",
              },
              {
                icon: Database,
                team: "Data",
                task: "Analytics workspace",
                color: "bg-chart-1/15 text-success-foreground",
              },
            ].map(({ icon: Icon, team, task, color }) => (
              <div key={team} className="flex items-center gap-3">
                <span className={cn("flex size-8 items-center justify-center rounded-lg", color)}>
                  <Icon className="size-4" />
                </span>
                <div className="flex-1">
                  <p className="text-xs">{team}</p>
                  <p className="text-xs text-muted-foreground">{task}</p>
                </div>
                <Check className="size-4 text-muted-foreground" />
              </div>
            ))}
          </CardContent>
        </Card>
        <Card size="sm" className="absolute right-[2%] bottom-[5%] w-[47%] rotate-6 shadow-lg">
          <CardHeader>
            <CardTitle className="flex items-center gap-2">
              <ShieldCheck className="size-4 text-primary" /> Role assignments
            </CardTitle>
          </CardHeader>
          <CardContent>
            <Badge variant="secondary">Workspace-scoped roles</Badge>
          </CardContent>
        </Card>
      </>
    ),
  },
  {
    title: "Secret injection proxy",
    description: "Agents receive placeholders. The proxy injects credentials for matching hosts.",
    alt: "Example HTTP/1.1 request: the agent sends agentz:resolve:env:GITHUB_TOKEN. The proxy reads the credential from the secret store and replaces the placeholder only if api.github.com matches the secret's allowed hosts. Other destinations keep the placeholder.",
    artwork: (
      <div className="absolute inset-x-[9%] top-[12%] flex flex-col items-center gap-3">
        <div className="w-full -rotate-3 overflow-hidden rounded-xl bg-card shadow-lg ring-1 ring-foreground/10">
          <div className="flex items-center justify-between border-b border-border px-4 py-3 text-xs">
            <span className="flex items-center gap-2">
              <Terminal className="size-4" /> Agent request
            </span>
            <Badge variant="secondary">HTTP/1.1</Badge>
          </div>
          <div className="flex flex-col gap-2 p-4 font-mono text-xs">
            <span className="text-muted-foreground">Authorization: Bearer</span>
            <span className="text-primary">agentz:resolve:env:GITHUB_TOKEN</span>
          </div>
        </div>
        <ArrowDown className="size-5 text-muted-foreground" />
        <div className="flex w-full items-center justify-center gap-3">
          <div className="flex size-16 shrink-0 items-center justify-center rounded-full bg-primary/10 text-primary ring-1 ring-primary/20">
            <ShieldCheck className="size-8 stroke-1" />
          </div>
          <div className="flex flex-col gap-1">
            <p className="text-sm font-medium">Injection proxy</p>
            <p className="text-xs text-muted-foreground">Match host, resolve key</p>
          </div>
          <span className="w-6 border-t-2 border-dashed border-muted-foreground/50" />
          <div className="flex flex-col items-center gap-1 text-xs">
            <LockKeyhole className="size-6 text-warning-foreground" /> Secret store
          </div>
        </div>
        <ArrowDown className="size-5 text-muted-foreground" />
        <div className="flex w-4/5 rotate-3 items-center gap-3 rounded-xl bg-card p-4 shadow-lg ring-1 ring-foreground/10">
          <CircleCheck className="size-6 shrink-0 text-success-foreground" />
          <div className="flex flex-col gap-1">
            <p className="font-mono text-xs">api.github.com</p>
            <p className="text-xs text-muted-foreground">Receives the real credential</p>
          </div>
        </div>
        <Badge variant="outline">Example request</Badge>
      </div>
    ),
  },
  {
    title: "Default-deny networking",
    description: "Sandbox policies limit sandbox egress to permitted destinations.",
    alt: "Example egress policy: an agent can reach a configured host and the inference gateway. Traffic to an unlisted external host is denied. Platform services also receive explicit network rules.",
    artwork: (
      <div className="absolute inset-x-[6%] top-[12%] bottom-[6%]">
        <div className="flex items-center justify-center gap-2">
          <ShieldCheck className="size-4 text-primary" />
          <span className="text-sm font-medium">Sandbox egress</span>
        </div>
        <div className="absolute top-[22%] bottom-[10%] left-0 flex w-[37%] flex-col items-center justify-center gap-3 rounded-[2rem] border-2 border-dashed border-primary bg-primary/5">
          <span className="flex size-16 items-center justify-center rounded-2xl bg-card text-primary shadow-sm ring-1 ring-foreground/10">
            <Bot className="size-9 stroke-1" />
          </span>
          <p className="text-sm font-medium">Agent</p>
          <Badge variant="secondary">Default deny</Badge>
        </div>
        <div className="absolute top-[24%] right-0 bottom-[12%] flex w-[63%] flex-col justify-between">
          {[
            {
              label: "Configured host",
              detail: "docs.example.com",
              icon: CircleCheck,
              color: "text-success-foreground",
              line: "border-success/40",
            },
            {
              label: "Platform service",
              detail: "Inference gateway",
              icon: CircleCheck,
              color: "text-primary",
              line: "border-primary/40",
            },
            {
              label: "Unlisted host",
              detail: "Denied",
              icon: CircleX,
              color: "text-destructive",
              line: "border-destructive border-t-2 border-dashed",
            },
          ].map(({ label, detail, icon: Icon, color, line }) => (
            <div key={label} className="flex items-center gap-3">
              <span className={cn("w-10 shrink-0 border-t", line)} />
              <Icon className={cn("size-6 shrink-0", color)} />
              <div className="flex flex-col gap-1">
                <p className="text-xs font-medium">{label}</p>
                <p className="text-xs text-muted-foreground">{detail}</p>
              </div>
            </div>
          ))}
        </div>
      </div>
    ),
  },
  {
    title: "Inspect execution traces",
    description: "Inspect model and tool spans, durations, and token usage in Lens.",
    alt: "Illustrative trace waterfall, not measured performance: a four-second agent span contains a 1.5-second model call, a one-second tool call, and a final 1.5-second model call. Lens exposes span timing and token usage.",
    artwork: (
      <div className="absolute inset-x-[7%] top-[14%] flex flex-col gap-5">
        <div className="flex items-center justify-between">
          <div className="flex flex-col gap-1">
            <p className="text-base font-medium">Execution timeline</p>
            <p className="text-xs text-muted-foreground">
              Agent <InlineArrow /> model <InlineArrow /> tool
            </p>
          </div>
        </div>
        <div className="grid grid-cols-[5rem_1fr] gap-x-3 gap-y-5">
          <span className="text-xs text-muted-foreground">Span</span>
          <div className="flex justify-between font-mono text-xs text-muted-foreground">
            <span>0s</span>
            <span>2s</span>
            <span>4s</span>
          </div>
          {[
            {
              label: "Agent",
              start: 0,
              width: 100,
              duration: "4.0s",
              color: "bg-primary/20 text-foreground",
            },
            {
              label: "Model",
              start: 0,
              width: 37.5,
              duration: "1.5s",
              color: "bg-chart-1/25 text-foreground",
            },
            {
              label: "Tool",
              start: 37.5,
              width: 25,
              duration: "1.0s",
              color: "bg-chart-4/25 text-foreground",
            },
            {
              label: "Model",
              start: 62.5,
              width: 37.5,
              duration: "1.5s",
              color: "bg-chart-1/25 text-foreground",
            },
          ].map(({ label, start, width, duration, color }, index) => (
            <div key={index} className="col-span-2 grid grid-cols-subgrid items-center">
              <span className="text-xs">{label}</span>
              <div className="relative border-x border-border">
                <span className="absolute inset-y-0 left-1/2 border-l-2 border-dashed border-muted-foreground/50" />
                <div
                  className={cn(
                    "relative rounded-md px-2 py-2 text-center font-mono text-xs",
                    color
                  )}
                  style={{ marginLeft: `${start}%`, width: `${width}%` }}
                >
                  {duration}
                </div>
              </div>
            </div>
          ))}
        </div>
        <div className="flex items-center justify-between border-t border-border pt-4 text-xs">
          <span className="text-muted-foreground">Per-span detail</span>
          <span className="flex items-center gap-2">
            Timing · Tokens · Errors <ArrowRight className="size-4 text-primary" />
          </span>
        </div>
      </div>
    ),
  },
]
