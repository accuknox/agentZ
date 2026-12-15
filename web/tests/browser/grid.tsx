import { useTable } from "@tanstack/react-table"
import { createRoot } from "react-dom/client"
import { AdminDataGrid, adminTableFeatures } from "@/components/admin-data-grid"
import { TooltipProvider } from "@/components/ui/tooltip"
import { createSecretColumns, secretColumnLayout } from "@/features/secrets/secret-columns"
import type { SecretListItem } from "@/lib/gateway/client"

const columns = createSecretColumns("example", async (_, state) => state, true)
const actor = { id: "1", name: "Alex", email: null, image: null }
const created = new Date().toISOString()

function Grid({ status }: { status?: SecretListItem["status"] }) {
  const rows: SecretListItem[] = status
    ? ["FIRST_KEY", "SECOND_KEY"].map((key) => ({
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
    : []
  const table = useTable({ columns, data: rows, features: adminTableFeatures, manualSorting: true })
  return (
    <TooltipProvider>
      <AdminDataGrid
        ariaLabel="Secrets"
        emptyState={null}
        layout={secretColumnLayout}
        loading={!status}
        loadingRows={2}
        rows={rows}
        table={table}
      />
    </TooltipProvider>
  )
}

const root = createRoot(document.querySelector("main")!)
root.render(<Grid />)
window.addEventListener("load-rows", () => root.render(<Grid status="accepted" />))
window.addEventListener("refresh-rows", () => root.render(<Grid status="ready" />))
