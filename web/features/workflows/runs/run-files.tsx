"use client"

import * as React from "react"
import { DownloadIcon, FileIcon, FilesIcon, FolderArchiveIcon } from "lucide-react"
import { toast } from "sonner"
import { FeatureButton } from "@/components/cluster-features"
import { finished, type StepsView } from "@/features/workflows/run-view"
import { Button } from "@/components/ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import {
  createRunFileDownload,
  type ArtifactRef,
  type CreateRunFileDownloadData,
  type RunStep,
  type StepOutput,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { browserCall } from "@/lib/gateway/call"

// Every sub-agent step stores its exported session under this output.
export const transcriptOutput = "transcript"
// Logs past this keep their tail, where failures are.
const maxLogLength = 512 << 10

export class FileError extends Error {
  constructor(
    message: string,
    readonly missing = false
  ) {
    super(message)
  }
}

/** StepSource names the workflow run or chat whose steps and files are read. */
export type StepSource = { workspaceId: string; path: CreateRunFileDownloadData["path"] }

// The bytes come from the bucket, or through the gateway for a customer cluster
// that keeps its bucket private.
export async function fileURL(source: StepSource, ref: ArtifactRef, signal?: AbortSignal) {
  const { data, error } = await createRunFileDownload({
    ...browserCall(source.workspaceId, signal),
    path: source.path,
    body: ref,
  })
  if (error) throw new FileError(error.message, error.code === "not_found")
  return new URL(data.url, await getGatewayBaseURL(signal)).href
}

async function download(source: StepSource, ref: ArtifactRef) {
  try {
    window.location.assign(await fileURL(source, ref))
  } catch (error) {
    toast.error("Could not download file", {
      description: error instanceof Error ? error.message : undefined,
    })
  }
}

function FileRow({
  source,
  step,
  output,
  from,
}: {
  source: StepSource
  step: RunStep
  output: StepOutput
  from?: string
}) {
  const Icon = output.type === "directory" ? FolderArchiveIcon : FileIcon
  return (
    <li className="flex min-h-10 items-center gap-2.5 py-1.5">
      <Icon aria-hidden className="size-4 shrink-0 text-muted-foreground" />
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="truncate font-mono text-[13px]">{output.name}</span>
        <span className="truncate text-xs text-muted-foreground">
          {from ?? (output.type === "directory" ? "Folder · .tar.gz" : "File")}
        </span>
      </span>
      <FeatureButton
        requires="StepFiles"
        size="icon-sm"
        variant="ghost"
        aria-label={`Download ${output.name}`}
        disabled={!finished(step)}
        title={finished(step) ? undefined : "Available when the step finishes"}
        onClick={() => void download(source, { step_id: step.id, output: output.name })}
      >
        <DownloadIcon />
      </FeatureButton>
    </li>
  )
}

/** StepFiles lists a step's declared outputs with downloads. */
export function StepFiles({ source, step }: { source: StepSource; step: RunStep }) {
  if (!step.outputs.length) return <Note>This step declares no files.</Note>
  return (
    <ul className="divide-y divide-border/60">
      {step.outputs.map((output) => (
        <FileRow key={output.name} source={source} step={step} output={output} />
      ))}
    </ul>
  )
}

/** RunFiles lists the files of the latest attempt of every succeeded step. */
export function RunFiles({
  source,
  view,
}: {
  source: StepSource
  view: Pick<StepsView, "steps" | "supersededBy">
}) {
  const files = view.steps
    .values()
    .filter((step) => step.status === "Succeeded" && !view.supersededBy.has(step.id))
    .flatMap((step) =>
      step.outputs
        .filter((output) => step.kind !== "subagent" || output.name !== transcriptOutput)
        .map((output) => ({ step, output }))
    )
    .toArray()
  if (!files.length) return null
  return (
    <Popover>
      <PopoverTrigger asChild>
        <Button size="sm" variant="ghost">
          <FilesIcon /> Files
          <span className="text-muted-foreground tabular-nums">{files.length}</span>
        </Button>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-80 p-0">
        <p className="border-b px-3 py-2 text-xs text-muted-foreground">
          Files of the latest attempt of each succeeded step
        </p>
        <ul className="max-h-80 divide-y divide-border/60 overflow-y-auto px-3">
          {files.map(({ step, output }) => (
            <FileRow
              key={`${step.id}/${output.name}`}
              source={source}
              step={step}
              output={output}
              from={step.name}
            />
          ))}
        </ul>
      </PopoverContent>
    </Popover>
  )
}

export function Note({ children }: { children: React.ReactNode }) {
  return <p className="text-sm text-muted-foreground">{children}</p>
}

export function Unavailable({
  step,
  error,
  file,
}: {
  step: RunStep
  error: unknown
  file: string
}) {
  if (error instanceof FileError && error.missing) {
    if (step.status === "Succeeded") return <Note>This step stored no {file}.</Note>
    const outcome = step.status === "Canceled" ? "was canceled" : "failed"
    return (
      <Note>
        No {file} was stored: the step {outcome} before writing one.
      </Note>
    )
  }
  return (
    <p className="text-sm text-destructive">
      Could not load the {file}
      {error instanceof Error ? `: ${error.message}` : "."}
    </p>
  )
}

type Log = { text: string; trimmed: boolean; done: boolean; error?: unknown }

/** StepLog streams a script step's archived log from the bucket, keeping its tail. */
export function StepLog({ source, step }: { source: StepSource; step: RunStep }) {
  const [log, setLog] = React.useState<Log>()
  const ready = finished(step)
  const { workspaceId } = source
  const { agentName, scope, scopeId } = source.path
  React.useEffect(() => {
    if (!ready) return
    const controller = new AbortController()
    let frame = 0
    let text = ""
    let trimmed = false
    const show = (done: boolean) => setLog({ text, trimmed, done })
    void (async () => {
      const url = await fileURL(
        { workspaceId, path: { agentName, scope, scopeId } },
        { step_id: step.id, log: true },
        controller.signal
      )
      const response = await fetch(url, { signal: controller.signal })
      if (!response.ok || !response.body)
        throw new FileError(`the download failed with HTTP ${response.status}`)
      const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
      for (let chunk = await reader.read(); !chunk.done; chunk = await reader.read()) {
        text += chunk.value
        if (text.length > maxLogLength) {
          const cut = text.length - maxLogLength
          const line = text.indexOf("\n", cut)
          text = text.slice(line < 0 ? cut : line + 1)
          trimmed = true
        }
        // Long logs render as they arrive, once per frame.
        frame ||= window.requestAnimationFrame(() => {
          frame = 0
          show(false)
        })
      }
      window.cancelAnimationFrame(frame)
      show(true)
    })().catch((error: unknown) => {
      if (!controller.signal.aborted) setLog({ text, trimmed, done: true, error })
    })
    return () => {
      controller.abort()
      window.cancelAnimationFrame(frame)
      setLog(undefined)
    }
  }, [ready, workspaceId, agentName, scope, scopeId, step.id])

  if (!ready) return <Note>The log is stored when the step finishes.</Note>
  if (log?.error) return <Unavailable step={step} error={log.error} file="log" />
  if (!log?.text && !log?.trimmed)
    return log?.done ? <Note>The log is empty.</Note> : <LogSkeleton />
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <div className="flex min-h-7 items-center gap-2 text-xs text-muted-foreground">
        {log.done ? null : <Spinner className="size-3" />}
        {log.trimmed ? <span>Showing the last {maxLogLength >> 10} KB</span> : null}
        <Button
          className="ml-auto"
          size="xs"
          variant="ghost"
          onClick={() => void download(source, { step_id: step.id, log: true })}
        >
          <DownloadIcon /> Download log
        </Button>
      </div>
      {log.text ? (
        <pre className="overflow-x-auto rounded-md bg-muted/60 p-3 font-mono text-xs leading-5 break-words whitespace-pre-wrap">
          {log.text}
        </pre>
      ) : null}
    </div>
  )
}

function LogSkeleton() {
  return (
    <div role="status" aria-label="Loading log" className="flex min-w-0 flex-col gap-2">
      <div className="flex min-h-7 items-center gap-2">
        <Skeleton className="h-3 w-20" />
        <Skeleton className="ml-auto h-6 w-16" />
      </div>
      <div className="flex flex-col gap-2 rounded-md bg-muted/60 p-3">
        <Skeleton className="h-3 w-3/4" />
        <Skeleton className="h-3 w-1/2" />
      </div>
    </div>
  )
}

export function TranscriptSkeleton() {
  return (
    <div role="status" aria-label="Loading transcript" className="flex min-w-0 flex-col">
      {[0, 1].map((index) => (
        <div key={index} className="flex flex-col gap-2 pb-4">
          <Skeleton className="h-4 w-24" />
          <Skeleton className="h-4 w-full" />
          <Skeleton className="h-4 w-2/3" />
        </div>
      ))}
    </div>
  )
}
