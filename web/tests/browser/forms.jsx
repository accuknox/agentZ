import { ProgressProvider } from "@bprogress/next/app"
import { Activity, useState } from "react"
import { createRoot } from "react-dom/client"
import {
  AppRouterContext,
  LayoutRouterContext,
} from "next/dist/shared/lib/app-router-context.shared-runtime"
import { TooltipProvider } from "@/components/ui/tooltip"
import { FormVisit } from "@/components/form-visit"
import { Consent } from "@/features/oauth/consent"
import { SandboxWizard, SandboxWizardSkeleton } from "@/features/sandboxes/wizard"

const workspace = { id: "workspace", name: "Test", organizationId: "org" }
const model = {
  id: "test/model",
  model: "Demo model",
  provider: "Demo",
  workspace_id: workspace.id,
}

function Forms() {
  const [visit, setVisit] = useState(1)
  const [visible, setVisible] = useState(true)
  const leave = () => setVisible(false)
  return (
    <AppRouterContext value={{ push: leave, replace: leave }}>
      <LayoutRouterContext value={{ parentRenderTree: { data: { bfcacheId: visit } } }}>
        <button onClick={() => setVisit(visit + 1)}>New visit</button>
        <button onClick={() => setVisible(!visible)}>Toggle route</button>
        <Activity mode={visible ? "visible" : "hidden"}>
          <FormVisit>
            <SandboxWizard
              mode="create"
              scope={{ organizationId: "org", basePath: "/sandboxes" }}
              immutableSkills={[]}
              immutableSkillsNextPageToken=""
              mcpConnections={[]}
              mcpConnectionsNextPageToken=""
              inferenceProviders={[]}
              inferencePools={[]}
              providersHref={{ pathname: "/providers" }}
              guardrailPolicies={[]}
              guardrailSettings={{ mandatoryPolicies: [] }}
            />
          </FormVisit>
          <Consent
            key={visit}
            request={{
              type: "api_key",
              clientId: "test",
              requestId: String(visit),
              expiresInDays: "90",
            }}
            client={{ name: "Test", owner: null, callback: "" }}
            user={{ name: "Test", email: "test@example.test" }}
            scopes={["inference:use"]}
            organizations={[{ id: "org", name: "Org" }]}
            workspaces={[workspace]}
            initialWorkspace={{ id: workspace.id, catalog: { models: [model], mcp: [] } }}
          />
        </Activity>
      </LayoutRouterContext>
    </AppRouterContext>
  )
}

createRoot(document.querySelector("main")).render(
  <ProgressProvider>
    <TooltipProvider>
      <SandboxWizardSkeleton mode="create" />
      <Forms />
    </TooltipProvider>
  </ProgressProvider>
)
