"use client"

import { queryOptions, useQuery } from "@tanstack/react-query"
import * as z from "zod"
import { finished } from "@/features/workflows/run-view"
import { projectTimeline } from "@/features/transcript/timeline"
import { Transcript } from "@/features/transcript/transcript"
import type { RunStep } from "@/lib/gateway/client"
import { zSessionInfo, zSessionMessageInfo } from "@/lib/gateway/client/zod.gen"
import {
  FileError,
  fileURL,
  TranscriptSkeleton,
  Note,
  transcriptOutput,
  Unavailable,
  type StepSource,
} from "./run-files"

const sessionExportSchema = z.object({ info: zSessionInfo, messages: z.array(zSessionMessageInfo) })

/** StepTranscript renders a sub-agent step's stored session. */
export function StepTranscript({ source, step }: { source: StepSource; step: RunStep }) {
  const transcript = useQuery(
    queryOptions({
      queryKey: ["stepTranscript", source, step.id],
      queryFn: async ({ signal }) => {
        const url = await fileURL(source, { step_id: step.id, output: transcriptOutput }, signal)
        const response = await fetch(url, { signal })
        if (!response.ok) throw new FileError(`the download failed with HTTP ${response.status}`)
        const { messages } = sessionExportSchema.parse(await response.json())
        return projectTimeline({ messages, isBusy: false, showWork: true, showSynthetic: true })
          .rows
      },
      enabled: finished(step),
      retry: (count, error) => !(error instanceof FileError) && count < 2,
      // A finished step's transcript never changes.
      staleTime: Infinity,
    })
  )
  if (!finished(step)) return <Note>The transcript is stored when the sub-agent finishes.</Note>
  if (transcript.isPending) return <TranscriptSkeleton />
  if (transcript.isError)
    return <Unavailable step={step} error={transcript.error} file="transcript" />
  return <Transcript rows={transcript.data} scope={`step:${step.id}`} />
}
