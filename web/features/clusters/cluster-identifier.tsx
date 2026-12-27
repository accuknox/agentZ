import { CopyButton } from "@/components/interior/copy-button"

export function ClusterIdentifier({
  value,
  label,
}: {
  value: string
  label: "installation ID" | "fingerprint"
}) {
  return (
    <span className="flex min-w-0 items-center gap-1">
      <code className="text-xs break-all">{value}</code>
      <CopyButton content={value} label={`Copy ${label}`} />
    </span>
  )
}
