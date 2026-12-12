import { zInferenceModel } from "@/lib/gateway/client/zod.gen"
import type { InferenceModel, InferenceModelEndpoint } from "@/lib/gateway/client"

const chatEndpoints: readonly InferenceModelEndpoint[] = [
  "/chat/completions",
  "/responses",
  "/messages",
]

/** isChatModel follows agentgateway's catalog: a model without endpoints is a chat model. */
export function isChatModel(model: Pick<InferenceModel, "endpoints">) {
  return (
    !model.endpoints?.length || model.endpoints.some((endpoint) => chatEndpoints.includes(endpoint))
  )
}

/** inferenceModelInput validates saved model metadata; only chat models need output limits and types. */
export const inferenceModelInput = zInferenceModel.superRefine((model, ctx) => {
  if (!isChatModel(model)) return
  if (model.modalities.output.length === 0) {
    ctx.addIssue({
      code: "custom",
      path: ["modalities", "output"],
      message: "Select at least one output type for chat models",
    })
  }
  if (model.limits.output === undefined) {
    ctx.addIssue({
      code: "custom",
      path: ["limits", "output"],
      message: "Enter maximum output tokens for chat models",
    })
  }
})
