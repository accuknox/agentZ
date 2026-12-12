"use client"

import { Webhook } from "lucide-react"
import Image from "next/image"
import { AmazonWebServices } from "@/components/brand-logos/amazon-web-services"
import { GoogleCloud } from "@/components/brand-logos/google-cloud"
import { OpenAI } from "@/components/brand-logos/openai"
import type { GuardrailConnection } from "@/lib/gateway/client"

export const guardrailProviderLabels: Record<GuardrailConnection["provider"], string> = {
  AccuKnox: "AccuKnox prompt firewall",
  OpenAI: "OpenAI moderation",
  Bedrock: "AWS Bedrock Guardrails",
  ModelArmor: "Google Model Armor",
  Webhook: "Custom webhook",
}

// GuardrailProviderIcon keeps branding consistent across forms, rows, and checks.
export function GuardrailProviderIcon({
  provider,
  className = "size-4 shrink-0",
}: {
  provider: GuardrailConnection["provider"]
  className?: string
}) {
  switch (provider) {
    case "AccuKnox":
      return (
        <Image
          alt=""
          className={className}
          height={256}
          src="/accuknox.webp"
          unoptimized
          width={256}
        />
      )
    case "Webhook":
      return <Webhook aria-hidden className={className} />
    case "OpenAI":
      return <OpenAI aria-hidden className={className} />
    case "Bedrock":
      return <AmazonWebServices aria-hidden className={className} />
    case "ModelArmor":
      return <GoogleCloud aria-hidden className={className} />
  }
}
