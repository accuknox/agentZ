import { McpRoute } from "@/features/mcps/mcp-page"

export const metadata = { title: "MCP connections" }

export default function WorkspaceMcpPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/mcps">
) {
  return <McpRoute {...props} workspace />
}
