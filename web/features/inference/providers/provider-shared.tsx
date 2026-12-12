"use client"

import { useState } from "react"
import { AmazonWebServices } from "@/components/brand-logos/amazon-web-services"
import { Anthropic } from "@/components/brand-logos/anthropic"
import { ClaudeAI } from "@/components/brand-logos/claude-ai"
import { Cloudflare } from "@/components/brand-logos/cloudflare"
import { Codex } from "@/components/brand-logos/codex"
import { Gemini } from "@/components/brand-logos/gemini"
import { GoogleCloud } from "@/components/brand-logos/google-cloud"
import { Meta } from "@/components/brand-logos/meta"
import { MicrosoftAzure } from "@/components/brand-logos/microsoft-azure"
import { OpenAI } from "@/components/brand-logos/openai"
import { XAI } from "@/components/brand-logos/xai"
import { Cloud, Cpu } from "lucide-react"
import type { InferenceProviderKind } from "@/lib/gateway/client"

/** providerKindLabels describes the configuration selected by each kind. */
export const providerKindLabels: Record<InferenceProviderKind, string> = {
  OpenAI: "OpenAI",
  OpenAICodex: "OpenAI Codex",
  ClaudeSubscription: "Claude subscription",
  Anthropic: "Anthropic",
  Gemini: "Google Gemini",
  OpenAICompatible: "OpenAI-compatible",
  AnthropicCompatible: "Anthropic-compatible",
  Bedrock: "Amazon Bedrock",
  VertexAI: "Google Vertex AI",
  Azure: "Microsoft Azure",
}

const subscriptionBrands: Partial<Record<InferenceProviderKind, string>> = {
  OpenAICodex: "codex",
  ClaudeSubscription: "claude",
}

function brandLogo(provider: string, className: string) {
  if (provider.startsWith("google-vertex")) return <GoogleCloud aria-hidden className={className} />
  if (provider.startsWith("cloudflare-")) return <Cloudflare aria-hidden className={className} />
  switch (provider) {
    case "amazon-bedrock":
      return <AmazonWebServices aria-hidden className={className} />
    case "anthropic":
      return <Anthropic aria-hidden className={className} />
    case "azure":
    case "azure-cognitive-services":
      return <MicrosoftAzure aria-hidden className={className} />
    case "claude":
      return <ClaudeAI aria-hidden className={className} />
    case "codex":
      return <Codex aria-hidden className={className} />
    case "custom":
      return <Cloud aria-hidden className={className} />
    case "google":
      return <Gemini aria-hidden className={className} />
    case "llama":
    case "meta":
      return <Meta aria-hidden className={className} />
    case "openai":
      return <OpenAI aria-hidden className={className} />
    case "xai":
      return <XAI aria-hidden className={className} />
    default:
      return undefined
  }
}

/** ProviderIcon renders the subscription or catalog provider brand. */
export function ProviderIcon({
  provider: catalogProvider,
  kind,
  className = "size-5",
  inverted = false,
}: {
  provider: string
  kind?: InferenceProviderKind
  className?: string
  inverted?: boolean
}) {
  const [failedProvider, setFailedProvider] = useState<string | null>(null)
  const provider = (kind && subscriptionBrands[kind]) ?? catalogProvider
  const logo =
    failedProvider === provider ? (
      <Cloud aria-hidden className={className} />
    ) : (
      brandLogo(provider, className)
    )
  if (logo) return logo

  return (
    // eslint-disable-next-line @next/next/no-img-element -- tiny external provider SVG
    <img
      aria-hidden
      alt=""
      className={`${className} shrink-0 ${inverted ? "invert dark:invert-0" : "dark:invert"}`}
      height={20}
      src={`https://models.dev/logos/${provider}.svg`}
      width={20}
      onError={() => {
        setFailedProvider(provider)
      }}
    />
  )
}

/** ProviderIcons shows each provider that can serve a model, including pool members. */
export function ProviderIcons({
  providers,
  className = "size-4 shrink-0",
}: {
  providers: string[]
  className?: string
}) {
  if (!providers.length) return <Cpu aria-label="Provider unavailable" className={className} />
  return (
    <span className="inline-flex shrink-0 items-center gap-1">
      {providers.map((provider) => (
        <ProviderIcon key={provider} provider={provider} className={className} />
      ))}
    </span>
  )
}
