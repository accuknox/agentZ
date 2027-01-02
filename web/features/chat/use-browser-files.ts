import { useState } from "react"
import { toast } from "sonner"
import { gatewayAuthenticatedFetch, getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import type { BrowserArtifact } from "@/lib/gateway/client"

const maxFiles = 20
const maxBytes = 90 * 1024 * 1024

/** Files moving between a person and the browser. */
export function useBrowserFiles({
  endpoint,
  workspaceId,
  viewer,
  tabId,
  reported = [],
}: {
  endpoint: string
  workspaceId: string
  viewer: string
  tabId?: string
  reported?: BrowserArtifact[]
}) {
  const [uploading, setUploading] = useState(false)
  const [dismissed, setDismissed] = useState<string>()

  async function request(params: Record<string, string>, init?: RequestInit) {
    const base = await getGatewayBaseURL()
    const response = await gatewayAuthenticatedFetch(
      `${base}${endpoint}?${new URLSearchParams(params)}`,
      { ...init, headers: { "X-AgentZ-Workspace-ID": workspaceId } }
    )
    if (!response.ok) throw new Error(`HTTP ${response.status}`)
    return response
  }

  async function download(file: BrowserArtifact) {
    try {
      const response = await request({ artifact: file.id })
      const url = URL.createObjectURL(await response.blob())
      const link = document.createElement("a")
      link.href = url
      link.download = file.fileName
      link.click()
      setTimeout(() => URL.revokeObjectURL(url), 60000)
    } catch {
      toast.error("Browser download is unavailable")
    }
  }

  async function upload(files: File[]) {
    if (!files.length || !tabId) return
    const bytes = files.reduce((total, file) => total + file.size, 0)
    if (files.length > maxFiles || bytes > maxBytes) {
      toast.error("Choose at most 20 files totalling 90 MiB")
      return
    }
    const body = new FormData()
    for (const file of files) body.append("files", file, file.name)
    setUploading(true)
    await request({ viewer, tabId }, { method: "PUT", body }).catch(() =>
      toast.error("Upload failed")
    )
    setUploading(false)
  }

  return {
    downloads: reported.slice(reported.findIndex((file) => file.id === dismissed) + 1),
    clearDownloads: () => setDismissed(reported.at(-1)?.id),
    download,
    upload,
    uploading,
  }
}
