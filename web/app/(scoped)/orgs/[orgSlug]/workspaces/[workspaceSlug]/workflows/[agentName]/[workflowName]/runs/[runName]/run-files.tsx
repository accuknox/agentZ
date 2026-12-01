"use client"

import * as React from "react"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { DownloadIcon, FileIcon, FilesIcon, FolderArchiveIcon } from "lucide-react"
import { toast } from "sonner"
import * as z from "zod"
import type { RunView } from "@/components/blocks/workflow/run-view"
import { projectTimeline } from "@/components/blocks/transcript/timeline"
import { Transcript } from "@/components/blocks/transcript/transcript"
import { Button } from "@/components/ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Spinner } from "@/components/ui/spinner"
import {
  createRunFileDownload,
  type ArtifactRef,
  type RunStep,
  type StepOutput,
  type WorkflowRunDetail,
} from "@/lib/gateway/client"
import { zSessionInfo, zSessionMessageInfo } from "@/lib/gateway/client/zod.gen"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"

// Every sub-agent step stores its exported session under this output.
const transcriptOutput = "transcript"
// Logs past this keep their tail, where failures are.
const maxLogLength = 512 << 10

const sessionExportSchema = z.object({ info: zSessionInfo, messages: z.array(zSessionMessageInfo) })

class FileError extends Error {
  constructor(
    message: string,
    readonly missing = false
  ) {
    super(message)
  }
}

/** FileRun names the run whose files are fetched, straight from the bucket. */
export type FileRun = Pick<WorkflowRunDetail, "agent_name" | "workflow_name" | "name"> & {
  workspaceId: string
}

const finished = (step: RunStep) => step.status !== "Queued" && step.status !== "Running"

// The gateway only signs the URL; the bytes come from the bucket.
async function fileURL(run: FileRun, ref: ArtifactRef, signal?: AbortSignal) {
  const { data, error } = await createRunFileDownload({
    baseUrl: await getGatewayBaseURL(),
    headers: { "X-AgentZ-Workspace-ID": run.workspaceId },
    path: { agentName: run.agent_name, workflowName: run.workflow_name, runName: run.name },
    body: ref,
    signal,
  })
  if (error) throw new FileError(error.message, error.code === "not_found")
  return data.url
}

async function download(run: FileRun, ref: ArtifactRef) {
  try {
    window.location.assign(await fileURL(run, ref))
  } catch (error) {
    toast.error("Could not download file", {
      description: error instanceof Error ? error.message : undefined,
    })
  }
}

function FileRow({
  run,
  step,
  output,
  from,
}: {
  run: FileRun
  step: RunStep
  output: StepOutput
  from?: string
}) {
  const Icon = output.type === "directory" ? FolderArchiveIcon : FileIcon
  return (
    <li className="flex min-h-10 items-center gap-2.5 py-1.5" data-file={output.name}>
      <Icon aria-hidden className="size-4 shrink-0 text-muted-foreground" />
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="truncate font-mono text-[13px]">{output.name}</span>
        <span className="truncate text-xs text-muted-foreground">
          {from ?? (output.type === "directory" ? "Folder · .tar.gz" : "File")}
        </span>
      </span>
      <Button
        size="icon-sm"
        variant="ghost"
        aria-label={`Download ${output.name}`}
        disabled={!finished(step)}
        title={finished(step) ? undefined : "Available when the step finishes"}
        onClick={() => void download(run, { step_id: step.id, output: output.name })}
      >
        <DownloadIcon />
      </Button>
    </li>
  )
}

/** StepFiles lists a step's declared outputs with downloads. */
export function StepFiles({ run, step }: { run: FileRun; step: RunStep }) {
  if (!step.outputs.length) return <Note>This step declares no files.</Note>
  return (
    <ul className="divide-y divide-border/60">
      {step.outputs.map((output) => (
        <FileRow key={output.name} run={run} step={step} output={output} />
      ))}
    </ul>
  )
}

/** RunFiles lists the files of the latest attempt of every succeeded step. */
export function RunFiles({ run, view }: { run: FileRun; view: RunView }) {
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
        <Button size="sm" variant="ghost" data-testid="run-files">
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
              run={run}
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

function Note({ children }: { children: React.ReactNode }) {
  return <p className="text-sm text-muted-foreground">{children}</p>
}

function Unavailable({ step, error, file }: { step: RunStep; error: unknown; file: string }) {
  if (error instanceof FileError && error.missing)
    return (
      <Note>
        {step.status === "Succeeded"
          ? `This step stored no ${file}.`
          : `No ${file} was stored: the step ${step.status === "Canceled" ? "was canceled" : "failed"} before writing one.`}
      </Note>
    )
  return (
    <p className="text-sm text-destructive">
      Could not load the {file}
      {error instanceof Error ? `: ${error.message}` : "."}
    </p>
  )
}

// A finished step's transcript never changes.
function transcriptQueryOptions(run: FileRun, step: RunStep) {
  return queryOptions({
    queryKey: ["stepTranscript", run, step.id],
    queryFn: async ({ signal }) => {
      const url = await fileURL(run, { step_id: step.id, output: transcriptOutput }, signal)
      const response = await fetch(url, { signal })
      if (!response.ok) throw new FileError(`the bucket answered ${response.status}`)
      const { messages } = sessionExportSchema.parse(await response.json())
      return projectTimeline({ messages, isBusy: false, showWork: true, showSynthetic: true }).rows
    },
    enabled: finished(step),
    retry: (count, error) => !(error instanceof FileError) && count < 2,
    staleTime: Infinity,
  })
}

/** StepTranscript renders a sub-agent step's stored session. */
export function StepTranscript({ run, step }: { run: FileRun; step: RunStep }) {
  const transcript = useQuery(transcriptQueryOptions(run, step))
  if (!finished(step)) return <Note>The transcript is stored when the sub-agent finishes.</Note>
  if (transcript.isPending) return <Loading>Loading transcript…</Loading>
  if (transcript.isError)
    return <Unavailable step={step} error={transcript.error} file="transcript" />
  return <Transcript rows={transcript.data} scope={`step:${step.id}`} />
}

type Log = { text: string; trimmed: boolean; done: boolean; error?: unknown }

/** StepLog streams a script step's archived log from the bucket, keeping its tail. */
export function StepLog({ run, step }: { run: FileRun; step: RunStep }) {
  const [log, setLog] = React.useState<Log>()
  const ready = finished(step)
  const { workspaceId, agent_name, workflow_name, name } = run
  React.useEffect(() => {
    if (!ready) return
    const controller = new AbortController()
    let frame = 0
    let text = ""
    let trimmed = false
    const show = (done: boolean) => setLog({ text, trimmed, done })
    void (async () => {
      const url = await fileURL(
        { workspaceId, agent_name, workflow_name, name },
        { step_id: step.id, log: true },
        controller.signal
      )
      const response = await fetch(url, { signal: controller.signal })
      if (!response.ok || !response.body)
        throw new FileError(`the bucket answered ${response.status}`)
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
  }, [ready, workspaceId, agent_name, workflow_name, name, step.id])

  if (!ready) return <Note>The log is stored when the step finishes.</Note>
  if (log?.error) return <Unavailable step={step} error={log.error} file="log" />
  if (!log) return <Loading>Loading log…</Loading>
  return (
    <div className="flex min-w-0 flex-col gap-2" data-testid="step-log">
      <div className="flex min-h-7 items-center gap-2 text-xs text-muted-foreground">
        {log.done ? null : <Spinner className="size-3" />}
        <span className="flex-1">
          {log.trimmed
            ? `Showing the last ${maxLogLength >> 10} KB`
            : log.done && !log.text
              ? "The log is empty."
              : null}
        </span>
        <Button
          size="xs"
          variant="ghost"
          onClick={() => void download(run, { step_id: step.id, log: true })}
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

function Loading({ children }: { children: React.ReactNode }) {
  return (
    <p className="flex items-center gap-2 text-sm text-muted-foreground">
      <Spinner className="size-3.5" /> {children}
    </p>
  )
}
