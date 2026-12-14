"use client"

import { useCallback, useMemo, useSyncExternalStore } from "react"
import * as z from "zod"

const storedModelRefSchema = z.object({
  modelID: z.string().min(1),
  providerID: z.string().min(1),
})

const chatModelStoragePayloadSchema = z.object({
  recent: z.array(storedModelRefSchema).catch([]),
  variant: z.record(z.string(), z.string()).catch({}),
})

type StoredModelRef = z.infer<typeof storedModelRefSchema>
type ChatModelStoragePayload = z.infer<typeof chatModelStoragePayloadSchema>

const MAX_RECENT_MODELS = 10
const emptyPayload: ChatModelStoragePayload = { recent: [], variant: {} }
const storageListeners = new Map<string, Set<() => void>>()

function parseStoragePayload(value: string | null | undefined): ChatModelStoragePayload {
  if (!value) return emptyPayload
  try {
    return chatModelStoragePayloadSchema.parse(JSON.parse(value))
  } catch {
    return emptyPayload
  }
}

function modelKey(model: StoredModelRef) {
  return `${model.providerID}/${model.modelID}`
}

function writeSnapshot(storageKey: string, payload: ChatModelStoragePayload) {
  window.localStorage.setItem(storageKey, JSON.stringify(payload))
  storageListeners.get(storageKey)?.forEach((listener) => listener())
}

export function useChatModelStorage(agentName: string) {
  const storageKey = `agentz:chat-model-state:${agentName}`
  const subscribe = useCallback(
    (onStoreChange: () => void) => {
      const listeners = storageListeners.get(storageKey) ?? new Set<() => void>()
      listeners.add(onStoreChange)
      storageListeners.set(storageKey, listeners)

      function handleStorage(event: StorageEvent) {
        if (event.key === storageKey || event.key === null) onStoreChange()
      }

      window.addEventListener("storage", handleStorage)
      return () => {
        listeners.delete(onStoreChange)
        if (listeners.size === 0) storageListeners.delete(storageKey)
        window.removeEventListener("storage", handleStorage)
      }
    },
    [storageKey]
  )
  const raw = useSyncExternalStore(
    subscribe,
    () => window.localStorage.getItem(storageKey),
    () => undefined
  )
  const snapshot = useMemo(() => parseStoragePayload(raw), [raw])

  const getVariant = useCallback(
    (model: StoredModelRef) => snapshot.variant[modelKey(model)],
    [snapshot.variant]
  )

  const pushRecent = useCallback(
    (model: StoredModelRef) => {
      const deduped = [
        model,
        ...snapshot.recent.filter((item) => modelKey(item) !== modelKey(model)),
      ]
      writeSnapshot(storageKey, {
        recent: deduped.slice(0, MAX_RECENT_MODELS),
        variant: snapshot.variant,
      })
    },
    [snapshot.recent, snapshot.variant, storageKey]
  )

  const setVariant = useCallback(
    (model: StoredModelRef, variant: string | undefined) => {
      const key = modelKey(model)
      const nextVariant = { ...snapshot.variant }

      if (variant) nextVariant[key] = variant
      else delete nextVariant[key]
      writeSnapshot(storageKey, { recent: snapshot.recent, variant: nextVariant })
    },
    [snapshot.recent, snapshot.variant, storageKey]
  )

  const clearInvalid = useCallback(
    (isValid: (model: StoredModelRef) => boolean) => {
      const recent = snapshot.recent.filter(isValid)
      const variant = Object.fromEntries(
        Object.entries(snapshot.variant).filter(([key]) => {
          const [providerID, ...modelID] = key.split("/")
          if (!providerID || modelID.length === 0) return false
          return isValid({ modelID: modelID.join("/"), providerID })
        })
      )

      if (
        recent.length === snapshot.recent.length &&
        Object.keys(variant).length === Object.keys(snapshot.variant).length
      )
        return
      writeSnapshot(storageKey, { recent, variant })
    },
    [snapshot.recent, snapshot.variant, storageKey]
  )

  return {
    clearInvalid,
    getVariant,
    pushRecent,
    ready: raw !== undefined,
    recent: snapshot.recent,
    setVariant,
  }
}
