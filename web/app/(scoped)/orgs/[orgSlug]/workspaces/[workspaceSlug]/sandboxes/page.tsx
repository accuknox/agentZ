import { SandboxesRoute } from "@/features/sandboxes/sandbox-page"

export const metadata = { title: "Sandboxes" }

export default function WorkspaceSandboxesPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/sandboxes">
) {
  return <SandboxesRoute {...props} workspace />
}
