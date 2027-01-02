import { createRoot } from "react-dom/client"
import { TooltipProvider } from "@/components/ui/tooltip"
import { SecretGrid } from "@/features/secrets/secret-columns"
import type { SecretListItem } from "@/lib/gateway/client"

const actor = { id: "1", name: "Alex", email: null, image: null }
const created = new Date().toISOString()
const keys = ["FIRST_KEY", "SECOND_KEY", ...Array.from({ length: 8 }, (_, i) => `KEY_${i}`)]

function Grid({
  canDelete = true,
  rowKeys = keys,
  status,
}: {
  canDelete?: boolean
  rowKeys?: string[]
  status?: SecretListItem["status"]
}) {
  const rows: SecretListItem[] | undefined =
    status &&
    rowKeys.map((key) => ({
      key,
      status,
      type: "static",
      hosts: ["example.com"],
      created_by: actor,
      last_modified_by: actor,
      created_at: created,
      message: "",
      reason: "",
    }))
  return (
    <TooltipProvider>
      <SecretGrid
        agentName="researcher"
        deleteAction={canDelete ? async (state) => state : undefined}
        emptyState={null}
        onSortingChange={() => {}}
        rows={rows}
        sorting={[{ id: "key", desc: false }]}
      />
    </TooltipProvider>
  )
}

const root = createRoot(document.querySelector("main")!)
root.render(<Grid />)
window.addEventListener("load-rows", () => root.render(<Grid status="accepted" />))
window.addEventListener("refresh-rows", () => root.render(<Grid status="ready" />))
window.addEventListener("insert-row", () =>
  root.render(<Grid rowKeys={["ADDED_KEY", ...keys]} status="ready" />)
)
window.addEventListener("revoke-delete", () =>
  root.render(<Grid canDelete={false} status="ready" />)
)
