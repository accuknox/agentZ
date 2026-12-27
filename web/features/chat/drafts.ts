"use client"

import { openDB, type DBSchema } from "idb"
import { useEffect, useState, useSyncExternalStore } from "react"
import { toast } from "sonner"
import type { PromptInputMessage } from "@/components/ai-elements/prompt-input"
import type {
  ChatInput,
  ChatInputRequest,
  CodingProject,
  CodingTextRequest,
} from "@/lib/gateway/client"
import type { SessionInfo } from "@opencode/client"

export type SessionDraft = {
  id: string
  scope: string
  projectId: CodingProject["id"]
  agentName: string
  createdAt: number
  sessionID?: SessionInfo["id"]
  checkout: string
  model?: CodingTextRequest["model"]
  mode?: SessionInfo["agent"]
  baseRef?: string
  message: PromptInputMessage
  submission?: PromptInputMessage
  prepared?: { sessionID: string; body: ChatInputRequest }
  queueEdit?: { item: ChatInput; sessionID: string; draft: PromptInputMessage }
}

export type DraftMetadata = Omit<SessionDraft, "message" | "submission" | "prepared" | "queueEdit">

interface DraftDatabase extends DBSchema {
  drafts: { key: [string, string]; value: SessionDraft; indexes: { scope: string } }
  discarded: { key: [string, string]; value: boolean }
}

type DraftChange = { scope: string; id: string; removed: boolean } | { cleared: true }
const empty: SessionDraft[] = []
const records = new Map<string, SessionDraft>()
// Metadata subscribers must never retain attachment Files or stale composer contents.
const metadata = new Map<string, DraftMetadata>()
const snapshots = new Map<string, SessionDraft[]>()
const pending = new Map<string, Promise<SessionDraft[]>>()
const listeners = new Set<() => void>()
const active = new Set<string>()
const persisted = new Set<string>()
const writes = new Map<string, ReturnType<typeof setTimeout>>()
const writing = new Map<string, symbol>()
const syncing = new Map<string, symbol>()
let database: ReturnType<typeof openDB<DraftDatabase>> | undefined
let channel: BroadcastChannel | undefined
let generation = 0

function setMetadata(
  key: string,
  {
    message: _message,
    submission: _submission,
    prepared: _prepared,
    queueEdit: _queueEdit,
    ...info
  }: SessionDraft
) {
  metadata.set(key, info)
}

// Start the pending IndexedDB transaction while a refresh is still navigating.
// By pagehide the browser may already be tearing down the document.
function flushDrafts() {
  sessionDrafts.flush()
}

function cancelSave(key: string) {
  clearTimeout(writes.get(key))
  writes.delete(key)
  if (!writes.size) window.removeEventListener("beforeunload", flushDrafts)
}

function forget() {
  generation += 1
  for (const timer of writes.values()) clearTimeout(timer)
  writes.clear()
  window.removeEventListener("beforeunload", flushDrafts)
  syncing.clear()
  records.clear()
  metadata.clear()
  persisted.clear()
  snapshots.clear()
  for (const listener of listeners) listener()
}

function forgetDraft(key: string) {
  syncing.delete(key)
  cancelSave(key)
  records.delete(key)
  metadata.delete(key)
  persisted.delete(key)
}

// The sidebar freezes an open draft's preview, just like the reference. Typing
// changes the durable record without notifying React or reordering the list.
function publish(scope: string) {
  const previous = snapshots.get(scope) ?? empty
  const rows = [...records.values()]
    .filter((draft) => draft.scope === scope && !draft.queueEdit)
    .flatMap((draft) => {
      if (active.has(JSON.stringify([scope, draft.id]))) {
        const row = previous.find((row) => row.id === draft.id)
        if (!row) return []
        if (
          row.agentName === draft.agentName &&
          row.sessionID === draft.sessionID &&
          row.submission === draft.submission
        )
          return row
        return { ...draft, message: row.message }
      }
      const message = draft.submission ?? draft.message
      if (!message.text.trim() && !message.files.length) return []
      return draft.submission ? { ...draft, message } : draft
    })
    .sort((a, b) => b.createdAt - a.createdAt)
  // Active message changes don't publish at all. Other changes are infrequent:
  // navigation, metadata edits, cross-tab updates, promotion and discard.
  if (rows.length !== previous.length || rows.some((row, index) => row !== previous[index])) {
    snapshots.set(scope, rows)
  } else if (!snapshots.has(scope)) {
    snapshots.set(scope, previous)
  }
  for (const listener of listeners) listener()
}

async function openDrafts(): ReturnType<typeof openDB<DraftDatabase>> {
  if (!channel) {
    channel = new BroadcastChannel("agentz-session-drafts")
    channel.onmessage = async ({ data }: MessageEvent<DraftChange>) => {
      if ("cleared" in data) {
        forget()
        return
      }
      if (!snapshots.has(data.scope)) return
      const key = JSON.stringify([data.scope, data.id])
      if (data.removed) {
        forgetDraft(key)
        publish(data.scope)
        return
      }
      if (writes.has(key) || writing.has(key)) return
      const sync = Symbol()
      syncing.set(key, sync)
      try {
        const db = await openDrafts()
        const draft = await db.get("drafts", [data.scope, data.id])
        if (syncing.get(key) !== sync) return
        if (draft) {
          records.set(key, draft)
          setMetadata(key, draft)
          persisted.add(key)
        } else {
          const current = records.get(key)
          if (!current || !persisted.has(key)) return
          if (active.has(key)) {
            records.set(key, {
              ...current,
              message: { text: "", files: [] },
              submission: undefined,
            })
          } else {
            forgetDraft(key)
          }
        }
        publish(data.scope)
      } catch {
        toast.error("Could not sync drafts")
      } finally {
        if (syncing.get(key) === sync) syncing.delete(key)
      }
    }
    window.addEventListener("pagehide", () => sessionDrafts.flush())
    document.addEventListener("visibilitychange", () => {
      if (document.hidden) sessionDrafts.flush()
    })
  }
  database ??= openDB<DraftDatabase>("agentz-coding-drafts", 4, {
    upgrade(db) {
      db.createObjectStore("discarded")
      db.createObjectStore("drafts", { keyPath: ["scope", "id"] }).createIndex("scope", "scope")
    },
    blocking() {
      void database?.then((db) => db.close())
      database = undefined
    },
    terminated() {
      database = undefined
    },
  }).catch((error) => {
    database = undefined
    throw error
  })
  return database
}

export function recoverMessage(
  submitted: PromptInputMessage,
  current: PromptInputMessage
): PromptInputMessage {
  const skills = new Set([...(submitted.skills ?? []), ...(current.skills ?? [])])
  return {
    requestID: current.text || current.files.length ? current.requestID : submitted.requestID,
    text: [submitted.text, current.text].filter(Boolean).join("\n\n"),
    files: [...submitted.files, ...current.files],
    skills: skills.size ? [...skills] : undefined,
  }
}

export function withDraftLock<T>(
  draft: Pick<SessionDraft, "scope" | "id">,
  submit: () => Promise<T>
) {
  return navigator.locks.request(
    `agentz-draft:${JSON.stringify([draft.scope, draft.id])}`,
    { ifAvailable: true },
    (lock) => {
      if (!lock) {
        const error = new Error("This draft is being sent in another tab")
        toast.error(error.message)
        throw error
      }
      return submit()
    }
  )
}

export const sessionDrafts = {
  get(scope: string, id: string): SessionDraft | undefined {
    return records.get(JSON.stringify([scope, id]))
  },
  async load(scope: string): Promise<SessionDraft[]> {
    if (snapshots.has(scope)) return [...records.values()].filter((draft) => draft.scope === scope)
    const existing = pending.get(scope)
    if (existing) return existing
    const version = generation
    const loading = (async () => {
      const db = await openDrafts()
      // Scope index avoids cloning other users' drafts and attachment Files.
      const rows = await db.getAllFromIndex("drafts", "scope", scope)
      if (version !== generation) return []
      const tx = db.transaction("drafts", "readwrite")
      void tx.done.catch(() => {})
      for (const row of rows) {
        const message = row.submission ?? row.message
        if (!message.text.trim() && !message.files.length && !row.sessionID && !row.queueEdit) {
          await tx.store.delete([scope, row.id])
          continue
        }
        const draft = row.submission
          ? {
              ...row,
              submission: undefined,
              message: recoverMessage(row.submission, row.message),
            }
          : row
        const key = JSON.stringify([scope, row.id])
        records.set(key, draft)
        setMetadata(key, draft)
        persisted.add(key)
      }
      await tx.done
      publish(scope)
      return [...records.values()].filter((draft) => draft.scope === scope)
    })()
    pending.set(scope, loading)
    try {
      return await loading
    } finally {
      pending.delete(scope)
    }
  },
  async start(
    scope: string,
    projectId: string,
    agentName: string,
    id?: string
  ): Promise<SessionDraft> {
    await this.load(scope).catch(() => {
      toast.error("Draft storage is unavailable. Keep this tab open to preserve your draft.")
    })
    if (id && !this.get(scope, id)) {
      const requested = id
      const discarded = await openDrafts()
        .then((db) => db.get("discarded", [scope, requested]))
        .catch(() => false)
      if (discarded) id = undefined
    }
    const existing = id
      ? this.get(scope, id)
      : [...records.values()].find(
          (draft) =>
            draft.scope === scope &&
            draft.projectId === projectId &&
            draft.agentName === agentName &&
            !draft.submission &&
            !draft.queueEdit &&
            !draft.sessionID &&
            !draft.message.text.trim() &&
            !draft.message.files.length &&
            !persisted.has(JSON.stringify([scope, draft.id])) &&
            !(snapshots.get(scope) ?? empty).some((row) => row.id === draft.id)
        )
    if (existing && (!projectId || existing.projectId === projectId)) return existing
    const draft: SessionDraft = {
      id: existing ? crypto.randomUUID() : (id ?? crypto.randomUUID()),
      scope,
      projectId,
      agentName,
      createdAt: Date.now(),
      checkout: "new",
      message: { text: "", files: [] },
    }
    const key = JSON.stringify([scope, draft.id])
    records.set(key, draft)
    setMetadata(key, draft)
    publish(scope)
    return draft
  },
  activate(scope: string, id: string): () => void {
    const key = JSON.stringify([scope, id])
    active.add(key)
    return () => {
      active.delete(key)
      this.flush(scope, id)
      publish(scope)
    }
  },
  update(scope: string, id: string, change: Partial<Omit<SessionDraft, "id" | "scope">>): void {
    const current = this.get(scope, id)
    if (!current) return
    const key = JSON.stringify([scope, id])
    syncing.delete(key)
    const draft = { ...current, ...change }
    if (
      draft.prepared &&
      (draft.agentName !== current.agentName ||
        (change.message &&
          !draft.submission &&
          change.message.requestID !== draft.prepared.body.id &&
          change.message.text))
    ) {
      draft.prepared = undefined
    }
    records.set(key, draft)
    const contentOnly = Object.keys(change).every((key) => key === "message")
    if (!contentOnly) setMetadata(key, draft)
    if (!contentOnly || !active.has(key)) publish(scope)
    if (!writes.size) window.addEventListener("beforeunload", flushDrafts)
    clearTimeout(writes.get(key))
    writes.set(
      key,
      setTimeout(() => this.flush(scope, id), 250)
    )
  },
  async flush(scope?: string, id?: string): Promise<void> {
    const saving: Promise<unknown>[] = []
    for (const key of writes.keys()) {
      const draft = records.get(key)
      if (scope && (draft?.scope !== scope || draft.id !== id)) continue
      cancelSave(key)
      if (!draft) continue
      const write = Symbol()
      writing.set(key, write)
      saving.push(
        (async () => {
          const db = await openDrafts()
          if (records.get(key) !== draft) return
          const tx = db.transaction(["drafts", "discarded"], "readwrite")
          void tx.done.catch(() => {})
          const store = tx.objectStore("drafts")
          // An explicit deletion in another tab wins over a stale queued write.
          // Its durable marker also covers suspended tabs that missed broadcasts.
          const markers = tx.objectStore("discarded")
          const identity: [string, string] = [draft.scope, draft.id]
          const discarded = await markers.get(identity)
          const cleared =
            discarded === undefined && persisted.has(key) && !(await store.getKey(identity))
          if (discarded || cleared) {
            await tx.done
            forgetDraft(key)
            publish(draft.scope)
            return
          }
          const message = draft.submission ?? draft.message
          const keep = Boolean(message.text.trim() || message.files.length || draft.queueEdit)
          const track = keep || persisted.has(key) || (await store.getKey(identity)) !== undefined
          if (keep) {
            await store.put(draft)
            if (discarded === false) await markers.delete(identity)
          } else {
            // A missed empty save is writable. Logout clears both stores.
            if (track) await markers.put(false, identity)
            await store.delete(identity)
          }
          await tx.done
          if (track) persisted.add(key)
          channel?.postMessage({
            scope: draft.scope,
            id: draft.id,
            removed: false,
          } satisfies DraftChange)
        })()
          .catch(() => toast.error("Could not save the draft. Keep this tab open to preserve it."))
          .finally(() => {
            if (writing.get(key) === write) writing.delete(key)
          })
      )
    }
    await Promise.all(saving)
  },
  remove(scope: string, id: string): void {
    if (!this.get(scope, id)) return
    forgetDraft(JSON.stringify([scope, id]))
    publish(scope)
    void openDrafts()
      .then(async (db) => {
        const tx = db.transaction(["drafts", "discarded"], "readwrite")
        void tx.done.catch(() => {})
        await tx.objectStore("discarded").put(true, [scope, id])
        await tx.objectStore("drafts").delete([scope, id])
        await tx.done
        channel?.postMessage({ scope, id, removed: true } satisfies DraftChange)
      })
      .catch(() => toast.error("Could not remove the saved draft"))
  },
  async clear(): Promise<void> {
    forget()
    try {
      const db = await openDrafts()
      channel?.postMessage({ cleared: true } satisfies DraftChange)
      const tx = db.transaction(["drafts", "discarded"], "readwrite")
      await Promise.all([
        tx.objectStore("drafts").clear(),
        tx.objectStore("discarded").clear(),
        tx.done,
      ])
    } catch {
      // Storage may already be unavailable or cleared by the browser.
    }
  },
}

export function useSessionDrafts(scope: string): SessionDraft[] | undefined {
  const [unavailable, setUnavailable] = useState<string>()
  useEffect(() => {
    void sessionDrafts.load(scope).catch(() => {
      setUnavailable(scope)
      toast.error("Could not load saved drafts")
    })
  }, [scope])
  return useSyncExternalStore(
    (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    () => snapshots.get(scope) ?? (unavailable === scope ? empty : undefined),
    () => undefined
  )
}

export function useSessionDraft(scope: string, id: string | null): DraftMetadata | undefined {
  return useSyncExternalStore(
    (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    () => (id ? metadata.get(JSON.stringify([scope, id])) : undefined),
    () => undefined
  )
}
