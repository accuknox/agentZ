import * as React from "react"
import { useQuery } from "@tanstack/react-query"
import dynamic from "next/dynamic"
import { Braces, Download, File, Presentation, CircleAlert } from "lucide-react"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { readAgentFileRawOptions } from "@/lib/gateway/client/@tanstack/react-query.gen"
import { useObjectURL } from "@/hooks/use-object-url"
import { downloadAgentFile } from "./file-queries"

const DocumentPreview = dynamic(
  () => import("./document-preview").then((module) => module.DocumentPreview),
  { ssr: false }
)

const SpreadsheetPreview = dynamic(
  () => import("./spreadsheet-preview").then((module) => module.SpreadsheetPreview),
  { ssr: false }
)

export type BinaryPreview = "document" | "image" | "pdf" | "spreadsheet"

const maxPreviewBytes = 8 << 20

export function BinaryPane({
  agentName,
  filename,
  path,
  presentation,
  preview,
  size,
  workspaceId,
}: {
  agentName: string
  filename: string
  path: string
  presentation: boolean
  preview?: BinaryPreview
  size: number
  workspaceId: string
}) {
  const tooLarge = size > maxPreviewBytes && (preview === "document" || preview === "spreadsheet")
  let unavailable = `Download ${filename} to view it`
  if (presentation) unavailable = "PowerPoint preview is not supported yet"
  if (tooLarge) unavailable = "Preview is limited to files smaller than 8 MB"

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex h-10 shrink-0 items-center gap-1 border-b px-2">
        <span className="min-w-0 flex-1 truncate px-1 font-mono text-xs text-muted-foreground">
          {path}
        </span>
        <Tooltip>
          <TooltipTrigger asChild>
            <Button
              aria-label="Download file"
              onClick={() => void downloadAgentFile(agentName, workspaceId, path, filename)}
              size="icon-sm"
              variant="ghost"
            >
              <Download />
            </Button>
          </TooltipTrigger>
          <TooltipContent>Download</TooltipContent>
        </Tooltip>
      </div>
      <div className="min-h-0 flex-1">
        {preview && !tooLarge ? (
          <RawPreview
            agentName={agentName}
            filename={filename}
            path={path}
            preview={preview}
            workspaceId={workspaceId}
          />
        ) : (
          <div className="flex h-full flex-col items-center justify-center gap-3 text-sm text-muted-foreground">
            {presentation ? <Presentation className="size-8" /> : <File className="size-8" />}
            {unavailable}
          </div>
        )}
      </div>
    </div>
  )
}

export function JSONPreview({ content }: { content: string }) {
  const formatted = React.useMemo(() => {
    try {
      return JSON.stringify(JSON.parse(content), null, 2)
    } catch {
      return content
    }
  }, [content])

  return (
    <pre className="min-h-full overflow-auto p-6 font-mono text-xs leading-5">
      <Braces className="mb-4 size-5 text-muted-foreground" />
      {formatted}
    </pre>
  )
}

function RawPreview({
  agentName,
  filename,
  path,
  preview,
  workspaceId,
}: {
  agentName: string
  filename: string
  path: string
  preview: BinaryPreview
  workspaceId: string
}) {
  const rawQuery = useQuery({
    ...readAgentFileRawOptions({
      headers: { "X-AgentZ-Workspace-ID": workspaceId },
      parseAs: "blob",
      path: { agentName },
      query: { path },
    }),
    gcTime: 0,
  })
  const url = useObjectURL(
    rawQuery.data && (preview === "image" || preview === "pdf") ? rawQuery.data : undefined
  )

  if (rawQuery.isError) {
    return (
      <Alert variant="destructive" className="p-6">
        <CircleAlert aria-hidden="true" />
        <AlertDescription>Could not load preview.</AlertDescription>
      </Alert>
    )
  }

  if (
    rawQuery.isPending ||
    !rawQuery.data ||
    ((preview === "image" || preview === "pdf") && !url)
  ) {
    return (
      <div
        aria-live="polite"
        className="flex h-full items-center justify-center gap-2 text-sm text-muted-foreground"
        role="status"
      >
        <Spinner /> Loading preview...
      </div>
    )
  }

  if (preview === "document") {
    return <DocumentPreview file={rawQuery.data} key={rawQuery.dataUpdatedAt} />
  }

  if (preview === "spreadsheet") {
    return <SpreadsheetPreview file={rawQuery.data} key={rawQuery.dataUpdatedAt} />
  }

  return preview === "image" ? (
    // eslint-disable-next-line @next/next/no-img-element -- object URLs are not supported by next/image.
    <img
      alt={`Preview of ${filename}`}
      className="h-full w-full object-contain p-6"
      height={1}
      src={url}
      width={1}
    />
  ) : (
    <iframe className="h-full w-full" src={url} title={`Preview of ${filename}`} />
  )
}
