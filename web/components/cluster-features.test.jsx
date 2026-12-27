import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { ClusterFeatures, FeatureButton, UnsupportedReason } from "@/components/cluster-features"
import { TooltipProvider } from "@/components/ui/tooltip"
import { NewInferenceProviderButton } from "@/features/inference/providers/new-provider-button"
import { NewMcpButton } from "@/features/mcps/new-mcp-button"
import { isClusterFailure } from "@/lib/resource-target"

const guidance =
  "This worker is too old for model providers. Ask the cluster's administrator to upgrade it."
const inference = { name: "Inference", label: "model providers", state: "incompatible", guidance }

function render(unavailable, children, feature = "Inference") {
  return renderToStaticMarkup(
    <TooltipProvider>
      <ClusterFeatures feature={feature} placement="Factory" unavailable={unavailable}>
        {children}
      </ClusterFeatures>
    </TooltipProvider>
  )
}

const provider = <NewInferenceProviderButton scope={{ organizationId: "org" }} />
const disabled = /<button[^>]*\sdisabled=""/

test("an unsupported feature disables its own action and explains how to fix it", () => {
  const html = render([inference], provider)
  expect(html).toMatch(disabled)
  expect(html).toContain("Some features are unavailable on Factory")
  expect(html).toContain("Ask the cluster&#x27;s administrator to upgrade it.")
  expect(html).not.toContain("Inference")
})

test("other actions stay available and their pages show no notice", () => {
  const html = render([inference], <NewMcpButton scope={{}} />, "MCPConnections")
  expect(html).not.toMatch(disabled)
  expect(html).not.toContain("Some features are unavailable")
})

test("a cluster with no reported incompatibility disables nothing", () => {
  expect(render([], provider)).not.toMatch(disabled)
})

test("an unsupported link cannot be followed, and Hosted keeps it", () => {
  const link = (
    <FeatureButton requires="Inference" href="/new">
      Add
    </FeatureButton>
  )
  expect(render([inference], link)).not.toContain("href")
  expect(renderToStaticMarkup(link)).toContain('href="/new"')
})

test("a saved view names the real cause", () => {
  const view = <UnsupportedReason feature="Inference">Factory is disconnected.</UnsupportedReason>
  expect(renderToStaticMarkup(view)).toBe("Factory is disconnected.")
  const html = render([inference], view)
  expect(html).not.toContain("disconnected")
})

test("only cluster failures leave the rest of a page usable", () => {
  expect(isClusterFailure({ code: "cluster_unavailable" })).toBe(true)
  expect(isClusterFailure({ code: "cluster_incompatible" })).toBe(true)
  expect(isClusterFailure({ code: "forbidden" })).toBe(false)
  expect(isClusterFailure(undefined)).toBe(false)
})
