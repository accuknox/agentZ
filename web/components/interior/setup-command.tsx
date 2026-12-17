import { CopyButton } from "@/components/interior/copy-button"

export function SetupCommand({ command, label }: { command: string; label: string }) {
  return (
    <div className="flex min-w-0 items-start gap-2 rounded-md border bg-muted/40 p-3">
      <pre className="min-w-0 flex-1 overflow-x-auto font-mono text-xs leading-relaxed wrap-break-word whitespace-pre-wrap">
        {command}
      </pre>
      <CopyButton content={command} label={label} />
    </div>
  )
}
