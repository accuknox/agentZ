import { rm } from "node:fs/promises"
import { basename, join } from "node:path"
import type { Chromium } from "./chromium"
import { saveArtifact } from "./driver"
import {
  artifacts,
  maxFileBytes,
  pending,
  privateUser,
  publishSession,
  scratch,
  tabs,
  type Download,
} from "./tabs"

/** Keeps each finished download for its conversation, and calls settled once none is left. */
export function trackDownloads(chrome: Chromium, settled: () => void) {
  const end = (guid: string) => {
    pending.delete(guid)
    if (!pending.size) settled()
  }
  const cancel = (guid: string, download: Download, reason: string) => {
    download.reason ??= reason
    void chrome.send("Browser.cancelDownload", { guid }).catch(() => {})
  }

  chrome.once("closed", () => {
    for (const guid of pending.keys()) {
      end(guid)
      void rm(join(scratch, guid + ".crdownload"), { force: true })
    }
  })
  chrome.on("Browser.downloadWillBegin", ({ guid, frameId, suggestedFilename }) => {
    const tab = tabs.get(frameId) ?? tabs.values().find((tab) => tab.frames.has(frameId))
    if (!tab) {
      void chrome.send("Browser.cancelDownload", { guid }).catch(() => {})
      return
    }
    pending.set(guid, {
      tab,
      name: basename(suggestedFilename),
      user: privateUser(tab),
      received: 0,
      changed: Date.now(),
    })
    publishSession(tab.control)
  })
  chrome.on("Browser.downloadProgress", ({ guid, state, receivedBytes }) => {
    const file = join(scratch, guid)
    const download = pending.get(guid)
    if (!download) {
      if (state !== "inProgress") void rm(file, { force: true })
      return
    }
    const { tab, name, user } = download
    if (state === "inProgress") {
      if (receivedBytes > download.received) download.changed = Date.now()
      download.received = receivedBytes
      let receiving = 0
      for (const { received } of pending.values()) receiving += received
      if (receivedBytes > maxFileBytes)
        cancel(guid, download, "Download stopped because downloads are limited to 90 MiB.")
      else if (receiving > artifacts.maxBytes)
        cancel(
          guid,
          download,
          "Download stopped because other downloads are using the browser's 256 MiB download space. Retry once they finish."
        )
      publishSession(tab.control)
      return
    }
    end(guid)
    if (state === "completed" && !download.reason) {
      void saveArtifact(
        tab,
        file,
        { fileName: name, mimeType: "application/octet-stream", sizeBytes: receivedBytes },
        user
      ).catch(() => {
        tab.error = "Download failed"
        publishSession(tab.control)
      })
      return
    }
    void rm(file, { force: true })
    if (download.reason) tab.error = download.reason
    publishSession(tab.control)
  })
}

/** Ends the downloads of a conversation that was deleted. */
export function cancelDownloads(session: string) {
  for (const [guid, { tab }] of pending)
    if (tab.session === session)
      void tab.cdp.chrome.send("Browser.cancelDownload", { guid }).catch(() => {})
}
