import type { AgentReadiness } from "@/components/agent-readiness"
import { type TokenUsage } from "@/components/ai-elements/context"
import type { ProviderModelItem } from "@/data/types"
import type { ChatInput } from "@/lib/gateway/client"
import {
  listAgentModelCatalogOptions,
  wakeAgentMutation,
} from "@/lib/gateway/client/@tanstack/react-query.gen"
import { createAgentOpencodeClient } from "@/lib/opencode/client"
import { opencodeErrorMessage } from "@/lib/opencode/errors"
import type { SessionMessageInfo } from "@opencode/client"
import { queryOptions, useMutation, useQuery } from "@tanstack/react-query"
import { useCallback, useEffect, useMemo, useState } from "react"
import { type ChatProps } from "./chat"
import type { ChatNotice } from "./chat-composer"
import type { ChatScope } from "./chat-context"
import { useChatModelStorage } from "./use-chat-model-storage"
import type { ChatHistory } from "./use-chat-session"

export const DEFAULT_REASONING_LEVEL = "__default__"

export type AssistantUsage = {
  usage: TokenUsage
  usedTokens: number
  maxTokens: number
}

function getAssistantUsage(
  messages: SessionMessageInfo[],
  models: ProviderModelItem[]
): AssistantUsage | undefined {
  for (let i = messages.length - 1; i >= 0; i--) {
    const message = messages[i]
    if (message?.type !== "assistant" || !message.tokens) continue

    const total =
      message.tokens.input +
      message.tokens.output +
      message.tokens.reasoning +
      message.tokens.cache.read +
      message.tokens.cache.write

    if (total <= 0) continue

    const model = models.find((item) => {
      return item.providerID === message.model.providerID && item.modelID === message.model.id
    })

    if (!model?.contextLimit || model.contextLimit <= 0) return
    return {
      maxTokens: model.contextLimit,
      usedTokens: total,
      usage: {
        inputTokens: message.tokens.input,
        outputTokens: message.tokens.output,
        reasoningTokens: message.tokens.reasoning,
        cacheReadTokens: message.tokens.cache.read,
      },
    }
  }
  return undefined
}

export function useChatModels(
  {
    agentName,
    draftModel,
    draftMode,
    onDraftModelChange,
    onDraftModeChange,
    sessionId,
    workspaceId,
    coding,
  }: ChatScope &
    Pick<
      ChatProps,
      "draftModel" | "draftMode" | "onDraftModelChange" | "onDraftModeChange" | "coding"
    >,
  { messages, session }: Pick<ChatHistory, "messages" | "session">,
  { readiness, wake, loaded }: { readiness: AgentReadiness; wake: () => void; loaded: boolean }
) {
  const live = readiness.kind === "idle"
  // The agent belongs to the session. A local choice holds until the next
  // send switches the session to it.
  const [modeSelection, setModeSelection] = useState<{ mode: string; agent?: string }>()
  const modeSelectionCurrent = modeSelection?.agent === session?.agent
  if (modeSelection && !modeSelectionCurrent) setModeSelection(undefined)
  const mode =
    (modeSelectionCurrent ? modeSelection?.mode : undefined) ??
    session?.agent ??
    (!sessionId ? draftMode : undefined) ??
    "build"

  const [model, setModel] = useState(
    draftModel ? `${draftModel.providerID}:${draftModel.modelID}` : ""
  )
  const [modelSelectorOpen, setModelSelectorOpen] = useState(false)
  const [reasoningLevel, setReasoningLevel] = useState<string>(DEFAULT_REASONING_LEVEL)
  const {
    clearInvalid,
    getVariant,
    pushRecent,
    ready: modelStorageReady,
    recent,
    setVariant,
  } = useChatModelStorage(agentName)
  const branding = useQuery({
    ...listAgentModelCatalogOptions({
      headers: { "X-AgentZ-Workspace-ID": workspaceId },
      path: { agentName },
    }),
    staleTime: 60_000,
  })
  const modelBrands = useMemo(
    () =>
      new Map(
        branding.data?.map((entry) => [`${entry.provider_id}:${entry.model_id}`, entry.providers])
      ),
    [branding.data]
  )

  const modelCatalog = useQuery(
    queryOptions({
      queryKey: ["opencode", "modelCatalog", workspaceId, agentName],
      queryFn: async () => {
        const client = await createAgentOpencodeClient(agentName, workspaceId)
        const [providers, catalog, defaultModel, agents] = await Promise.all([
          client.provider.list(),
          client.model.list({ types: ["chat"] }),
          client.model.default(),
          client.agent.list(),
        ]).catch((error) => {
          throw new Error(opencodeErrorMessage(error, "Failed to load models"))
        })
        const names = new Map(providers.data.map((provider) => [provider.id, provider.name]))
        const models = catalog.data
          .filter((model) => model.enabled)
          .map((model): ProviderModelItem => ({
            chef: names.get(model.providerID) ?? model.providerID,
            chefSlug: model.providerID,
            contextLimit: model.limit.context,
            id: `${model.providerID}:${model.id}`,
            modelID: model.id,
            name: model.name,
            providerID: model.providerID,
            variants: model.variants.length
              ? model.variants.map((variant) => variant.id)
              : undefined,
          }))

        return {
          agents: agents.data,
          chefs: [...new Set(models.map((item) => item.chef))],
          defaultModel: defaultModel.data,
          models,
        }
      },
      // Read once the Agent is ready. A cached catalog keeps sends working while it sleeps.
      enabled: live,
      staleTime: 60_000,
    })
  )
  const catalog = modelCatalog.data
  const catalogAgent = catalog?.agents.find((item) => item.id === agentName)
  const modes = catalog?.agents.filter((agent) => agent.mode !== "subagent" && !agent.hidden)
  const activeMode = modes?.find((agent) => agent.id === mode)
  const nextMode = mode === "plan" ? "build" : "plan"

  const models = useMemo(() => catalog?.models ?? [], [catalog?.models])
  const chefs = useMemo(() => catalog?.chefs ?? [], [catalog?.chefs])
  const sessionModel = session?.model
  const agentModel = catalogAgent?.model
  const selectedModel = (() => {
    const findModel = (providerID: string | undefined, modelID: string) =>
      models.find((item) => item.providerID === providerID && item.modelID === modelID)
    const explicitModel = model ? models.find((item) => item.id === model) : undefined
    if (explicitModel) return explicitModel
    if (sessionId && !session) return undefined

    if (sessionModel) {
      const match = findModel(sessionModel.providerID, sessionModel.id)
      if (match) return match
    }

    if (agentModel) {
      const match = findModel(agentModel.providerID, agentModel.id)
      if (match) return match
    }

    const defaultModel = catalog?.defaultModel
    if (defaultModel) {
      const match = findModel(defaultModel.providerID, defaultModel.id)
      if (match) return match
    }

    for (const storedModel of recent) {
      const match = findModel(storedModel.providerID, storedModel.modelID)
      if (match) return match
    }

    return models[0]
  })()
  // A conversation loaded before its Agent slept can queue, and a new chat
  // sends once its Agent wakes. Anything else waits.
  const sendWaiting =
    !live &&
    (readiness.kind === "failed" ||
      (sessionId ? !loaded || !selectedModel : readiness.kind === "unknown"))
  const [nudge, setNudge] = useState(0)
  const wakePicked = useMutation({ ...wakeAgentMutation(), retry: 3 })
  const wakeOnIntent = () => {
    if (readiness.kind === "asleep") wake()
  }
  const reasoningVariants = selectedModel?.variants ?? []
  let fallbackReasoningLevel = DEFAULT_REASONING_LEVEL
  if (selectedModel && reasoningVariants.length > 0) {
    const variants = new Set(reasoningVariants)
    if (
      sessionModel?.providerID === selectedModel.providerID &&
      sessionModel.id === selectedModel.modelID &&
      sessionModel.variant &&
      variants.has(sessionModel.variant)
    ) {
      fallbackReasoningLevel = sessionModel.variant
    } else if (
      agentModel?.providerID === selectedModel.providerID &&
      agentModel.id === selectedModel.modelID &&
      agentModel.variant &&
      variants.has(agentModel.variant)
    ) {
      fallbackReasoningLevel = agentModel.variant
    } else {
      const storedVariant = getVariant({
        modelID: selectedModel.modelID,
        providerID: selectedModel.providerID,
      })
      if (storedVariant && variants.has(storedVariant)) {
        fallbackReasoningLevel = storedVariant
      }
    }
  }
  const selectedReasoningLevel =
    reasoningLevel !== DEFAULT_REASONING_LEVEL && reasoningVariants.includes(reasoningLevel)
      ? reasoningLevel
      : fallbackReasoningLevel
  const selectedReasoningVariant =
    selectedReasoningLevel === DEFAULT_REASONING_LEVEL ? undefined : selectedReasoningLevel

  // Reverted turns are dropped on the next prompt, so exclude them from the
  // context usage indicator.
  const revertMessageID = session?.revert?.messageID
  const contextMessages = revertMessageID
    ? messages.filter((message) => message.id < revertMessageID)
    : messages
  const contextUsage = getAssistantUsage(contextMessages, models)

  useEffect(() => {
    if (models.length === 0 || !modelStorageReady) return
    clearInvalid((storedModel) => {
      return models.some((item) => {
        return item.providerID === storedModel.providerID && item.modelID === storedModel.modelID
      })
    })
  }, [clearInvalid, modelStorageReady, models])

  const handleModelSelect = (modelId: string) => {
    const selected = models.find((item) => item.id === modelId)
    if (!selected) return
    setModel(modelId)
    onDraftModelChange?.({ modelID: selected.modelID, providerID: selected.providerID })
    setReasoningLevel(DEFAULT_REASONING_LEVEL)
    setModelSelectorOpen(false)
  }

  const handleReasoningLevelChange = useCallback(
    (value: string) => {
      setReasoningLevel(value)
      if (!selectedModel) return
      setVariant(
        { modelID: selectedModel.modelID, providerID: selectedModel.providerID },
        value === DEFAULT_REASONING_LEVEL ? undefined : value
      )
    },
    [selectedModel, setVariant]
  )

  function restoreModel(item: ChatInput) {
    const model = models.find(
      (entry) =>
        entry.modelID === item.content.model.modelID &&
        entry.providerID === item.content.model.providerID
    )
    if (model) {
      setModel(model.id)
      setVariant(item.content.model, item.content.variant)
      setReasoningLevel(item.content.variant ?? DEFAULT_REASONING_LEVEL)
    }
    if (coding && item.content.agent)
      setModeSelection({ mode: item.content.agent, agent: session?.agent })
  }
  let modelNotice: ChatNotice | undefined
  const loading = modelCatalog.isPending || Boolean(sessionId && !session && !selectedModel)
  if (live && !selectedModel && !loading) {
    modelNotice = modelCatalog.isFetching
      ? { message: "Checking models..." }
      : {
          message: modelCatalog.isError
            ? "Couldn’t load models"
            : "No chat models are available for this agent.",
          action: "Retry",
          onClick: () => void modelCatalog.refetch(),
        }
  }
  return {
    modelNotice,
    selector: {
      modelSelectorOpen,
      setModelSelectorOpen,
      modelBrands,
      loading,
      models,
      chefs,
      selectedModel,
      selectedReasoningLevel,
      handleModelSelect,
      handleReasoningLevelChange,
    },
    modeControl: {
      mode,
      available: Boolean(activeMode),
      permissions: activeMode?.permissions,
      canToggle: Boolean(modes?.some((agent) => agent.id === nextMode)),
      tooltip: modes?.some((agent) => agent.name === nextMode)
        ? `Switch to ${nextMode === "plan" ? "Plan" : "Build"}`
        : "Chat mode unavailable",
      toggle: () => {
        setModeSelection({ mode: nextMode, agent: session?.agent })
        onDraftModeChange?.(nextMode)
      },
    },
    selection: { selectedModel, selectedReasoningVariant, sendWaiting, wakeOnIntent, pushRecent },
    restoreModel,
    wakePicked: (name: string) =>
      wakePicked.mutate({
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName: name },
      }),
    nudge,
    nudgeAgent: () => setNudge((count) => count + 1),
    contextUsage,
  }
}
