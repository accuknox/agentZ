import { useUnsupported } from "@/components/cluster-features"
import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import dynamic from "next/dynamic"
import { Code2, Copy, Download, Eye, Info, Save, TriangleAlert } from "lucide-react"
import { toast } from "sonner"
import { MessageResponse } from "@/components/ai-elements/message"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { RequestError } from "@/components/request-error"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import {
  readAgentFileOptions,
  readAgentFileQueryKey,
  statAgentFileOptions,
  statAgentFileQueryKey,
  writeAgentFileMutation,
} from "@/lib/gateway/client/@tanstack/react-query.gen"
import { downloadAgentFile } from "./file-queries"
import { type BinaryPreview, BinaryPane, JSONPreview } from "./file-previews"

const CodeEditor = dynamic(
  () => import("@/components/code-editor").then((module) => module.CodeEditor),
  { ssr: false }
)

const DelimitedPreview = dynamic(
  () => import("./spreadsheet-preview").then((module) => module.DelimitedPreview),
  { ssr: false }
)

export type Draft = {
  conflict: boolean
  content: string
  dirty: boolean
  lineEnding: "\n" | "\r\n"
  truncated: boolean
  version: string
}

const binaryPreviews = new Map<string, BinaryPreview>([
  ["application/pdf", "pdf"],
  ["application/vnd.openxmlformats-officedocument.wordprocessingml.document", "document"],
  ["application/vnd.ms-excel", "spreadsheet"],
  ["application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", "spreadsheet"],
])

function draftFromFile(file: Pick<Draft, "content" | "truncated" | "version">): Draft {
  return {
    conflict: false,
    content: file.content.replaceAll("\r\n", "\n"),
    dirty: false,
    lineEnding: file.content.includes("\r\n") ? "\r\n" : "\n",
    truncated: file.truncated,
    version: file.version,
  }
}

export function EditorPane({
  agentName,
  draft,
  path,
  setDraft,
  workspaceId,
}: {
  agentName: string
  draft?: Draft
  path: string
  setDraft: (draft: Draft) => void
  workspaceId: string
}) {
  const queryClient = useQueryClient()
  const draftRef = React.useRef(draft)
  const [preview, setPreview] = React.useState(false)
  const unsupported = useUnsupported("AgentFiles")
  const headers = { "X-AgentZ-Workspace-ID": workspaceId }
  const statQuery = useQuery({
    ...statAgentFileOptions({ headers, path: { agentName }, query: { path } }),
    enabled: !unsupported,
    refetchInterval: 2_000,
  })
  const mediaType = statQuery.data?.media_type
  const image = mediaType?.startsWith("image/") === true
  const presentation =
    mediaType === "application/vnd.openxmlformats-officedocument.presentationml.presentation"
  let binaryPreview = mediaType ? binaryPreviews.get(mediaType) : undefined
  if (image) binaryPreview = "image"
  const readText = mediaType !== undefined && binaryPreview === undefined && !presentation
  const fileQuery = useQuery({
    ...readAgentFileOptions({ headers, path: { agentName }, query: { path } }),
    enabled: readText && !unsupported,
    retry: (failures, error) => error.code !== "unsupported_media_type" && failures < 3,
  })
  const unsupportedText = fileQuery.isError && fileQuery.error.code === "unsupported_media_type"
  const text = readText && !unsupportedText
  const refetchFile = fileQuery.refetch
  const save = useMutation({
    ...writeAgentFileMutation(),
    onError: (error) => {
      const current = draftRef.current
      if (!current) {
        return
      }
      if (error.code === "file_version_conflict") {
        setDraft({ ...current, conflict: true })
        return
      }
      toast.error("Could not save file", { description: error.message })
    },
    onSuccess: (metadata, variables) => {
      const current = draftRef.current
      if (!current) {
        return
      }
      const saved = variables.body.content.replaceAll("\r\n", "\n")
      setDraft({
        ...current,
        conflict: false,
        dirty: current.content !== saved,
        version: metadata.version,
      })
      queryClient.setQueryData(
        readAgentFileQueryKey({ headers, path: { agentName }, query: { path } }),
        (current) =>
          current
            ? {
                ...current,
                content: variables.body.content,
                modified_at: metadata.modified_at,
                version: metadata.version,
              }
            : current
      )
      queryClient.setQueryData(
        statAgentFileQueryKey({ headers, path: { agentName }, query: { path } }),
        metadata
      )
      toast.success("File saved")
    },
  })

  React.useEffect(() => {
    draftRef.current = draft
  }, [draft])

  React.useEffect(() => {
    const file = fileQuery.data
    if (!file) {
      return
    }
    if (!draft || !draft.dirty) {
      if (
        draft?.content === file.content.replaceAll("\r\n", "\n") &&
        draft.truncated === file.truncated &&
        draft.version === file.version
      ) {
        return
      }
      setDraft(draftFromFile(file))
      return
    }
    if (draft.version !== file.version && !draft.conflict) {
      setDraft({ ...draft, conflict: true })
    }
  }, [draft, fileQuery.data, setDraft])

  React.useEffect(() => {
    const version = statQuery.data?.version
    if (!version || !draft || version === draft.version) {
      return
    }
    if (draft.dirty) {
      if (!draft.conflict) {
        setDraft({ ...draft, conflict: true })
      }
      return
    }
    void refetchFile()
  }, [draft, refetchFile, setDraft, statQuery.data?.version])

  const filename = path.slice(path.lastIndexOf("/") + 1)
  const markdown = mediaType === "text/markdown" || /\.mdx?$/.test(filename)
  const json = mediaType === "application/json" || /\.jsonc?$/.test(filename)
  const html = mediaType === "text/html" || /\.html?$/.test(filename)
  const csv = mediaType?.startsWith("text/csv") === true
  const tsv = mediaType?.startsWith("text/tab-separated-values") === true
  const canPreview = markdown || json || html || csv || tsv
  const saveDraft = (overwrite = false, version = draft?.version) => {
    if (!draft || !version || unsupported || draft.truncated || save.isPending) {
      return
    }
    save.mutate({
      body: {
        content:
          draft.lineEnding === "\r\n" ? draft.content.replaceAll("\n", "\r\n") : draft.content,
        expected_version: version,
        overwrite,
        path,
      },
      headers,
      path: { agentName },
    })
  }

  // An open draft outlives the feature, so its text is never taken away.
  if (unsupported && !(draft && statQuery.data)) {
    return (
      <div className="flex h-full items-center justify-center p-6">
        <Alert variant="info">
          <Info aria-hidden="true" />
          <AlertTitle>Could not open {filename}</AlertTitle>
          <AlertDescription>{unsupported}</AlertDescription>
        </Alert>
      </div>
    )
  }

  if (!unsupported && (statQuery.isError || (fileQuery.isError && !unsupportedText))) {
    return (
      <div className="flex h-full items-center justify-center p-6">
        <RequestError
          title={`Could not open ${filename}`}
          description="The file is unavailable or could not be read."
          onRetry={async () => {
            await Promise.all([statQuery.refetch(), readText ? fileQuery.refetch() : undefined])
          }}
        />
      </div>
    )
  }

  if (!statQuery.data || (readText && fileQuery.isPending)) {
    return (
      <div
        aria-live="polite"
        className="flex h-full items-center justify-center gap-2 text-sm text-muted-foreground"
        role="status"
      >
        <Spinner /> Loading {filename}...
      </div>
    )
  }

  if (!text) {
    return (
      <BinaryPane
        agentName={agentName}
        filename={filename}
        path={path}
        presentation={presentation}
        preview={binaryPreview}
        size={statQuery.data.size}
        workspaceId={workspaceId}
      />
    )
  }

  if (!draft) {
    return (
      <div
        aria-live="polite"
        className="flex h-full items-center justify-center gap-2 text-sm text-muted-foreground"
        role="status"
      >
        <Spinner /> Loading {filename}...
      </div>
    )
  }

  let previewContent: React.ReactNode = null
  if (markdown)
    previewContent = (
      <MessageResponse className="mx-auto max-w-3xl px-8 py-6">{draft.content}</MessageResponse>
    )
  else if (json) previewContent = <JSONPreview content={draft.content} />
  else if (csv || tsv)
    previewContent = <DelimitedPreview content={draft.content} delimiter={tsv ? "\t" : ","} />
  else if (html)
    previewContent = (
      <iframe
        className="h-full w-full bg-white"
        sandbox="allow-scripts"
        srcDoc={draft.content}
        title={`Preview of ${filename}`}
      />
    )

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex h-10 shrink-0 items-center gap-1 border-b px-2">
        <span className="min-w-0 flex-1 truncate px-1 font-mono text-xs text-muted-foreground">
          {path}
        </span>
        {canPreview ? (
          <Tooltip>
            <TooltipTrigger asChild>
              <Button
                aria-label={preview ? "Show source" : "Preview file"}
                onClick={() => setPreview((current) => !current)}
                size="icon-sm"
                variant={preview ? "secondary" : "ghost"}
              >
                {preview ? <Code2 /> : <Eye />}
              </Button>
            </TooltipTrigger>
            <TooltipContent>{preview ? "Show source" : "Preview"}</TooltipContent>
          </Tooltip>
        ) : null}
        <Tooltip>
          <TooltipTrigger asChild>
            <LoadingButton
              pending={save.isPending}
              aria-label={save.isPending ? "Saving file" : "Save file"}
              disabled={
                !draft.dirty || save.isPending || draft.truncated || unsupported !== undefined
              }
              onClick={() => saveDraft()}
              size="icon-sm"
              variant="ghost"
            >
              <Save />
            </LoadingButton>
          </TooltipTrigger>
          <TooltipContent>{save.isPending ? "Saving..." : "Save file"}</TooltipContent>
        </Tooltip>
        <Tooltip>
          <TooltipTrigger asChild>
            <Button
              aria-label="Download file"
              disabled={unsupported !== undefined}
              onClick={() => void downloadAgentFile(agentName, workspaceId, path, filename)}
              size="icon-sm"
              variant="ghost"
            >
              <Download />
            </Button>
          </TooltipTrigger>
          <TooltipContent>Download</TooltipContent>
        </Tooltip>
        <Tooltip>
          <TooltipTrigger asChild>
            <Button
              aria-label="Copy file contents"
              onClick={() => {
                void navigator.clipboard
                  .writeText(draft.content)
                  .catch(() => toast.error("Could not copy file contents"))
              }}
              size="icon-sm"
              variant="ghost"
            >
              <Copy />
            </Button>
          </TooltipTrigger>
          <TooltipContent>Copy</TooltipContent>
        </Tooltip>
      </div>

      {unsupported ? (
        <Alert variant="info" className="shrink-0 px-3 py-2">
          <Info aria-hidden="true" />
          <AlertTitle>Saving is unavailable</AlertTitle>
          <AlertDescription>
            {unsupported}
            {draft.dirty ? " Your changes stay here while this page is open." : null}
          </AlertDescription>
        </Alert>
      ) : null}

      {draft.truncated ? (
        <Alert variant="warning" className="shrink-0 px-3 py-2">
          <TriangleAlert aria-hidden="true" />
          <AlertTitle>Large file opened read-only</AlertTitle>
          <AlertDescription>
            The editor shows a truncated preview. Download the file to view it in full.
          </AlertDescription>
        </Alert>
      ) : null}

      {draft.conflict && !unsupported ? (
        <Alert variant="warning" className="shrink-0 px-3 py-2">
          <TriangleAlert aria-hidden="true" />
          <AlertTitle>This file changed on disk</AlertTitle>
          <AlertDescription className="mt-1">
            Reload the Agent copy, or overwrite it with your draft.
          </AlertDescription>
          <div className="mt-2 flex flex-wrap gap-2">
            <Button
              onClick={() =>
                void fileQuery.refetch().then((result) => {
                  if (result.data) setDraft(draftFromFile(result.data))
                })
              }
              size="sm"
              variant="outline"
            >
              Reload
            </Button>
            <Button
              onClick={() =>
                void statQuery.refetch().then((result) => {
                  if (result.data) {
                    saveDraft(true, result.data.version)
                  }
                })
              }
              size="sm"
            >
              Overwrite
            </Button>
          </div>
        </Alert>
      ) : null}

      <div className="min-h-0 flex-1 overflow-hidden">
        {preview && canPreview ? (
          <div className="h-full animate-in overflow-auto duration-120 fade-in-0" key="preview">
            {previewContent}
          </div>
        ) : (
          <div className="h-full animate-in duration-120 fade-in-0" key="editor">
            <CodeEditor
              filename={filename}
              key={path}
              onChange={(content) => setDraft({ ...draft, content, dirty: true })}
              onSave={() => {
                if (draft.dirty) {
                  saveDraft()
                }
              }}
              readOnly={draft.truncated}
              value={draft.content}
            />
          </div>
        )}
      </div>
    </div>
  )
}
