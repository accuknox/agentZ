// Prints the user rows the web chat timeline projects from migrated transcripts
// (one JSON object per line on stdin). Run by the host's Bun with web's dependencies.
import type { SessionMessageInfo } from "@opencode/client"
import { projectTimeline } from "../../../../web/components/blocks/transcript/timeline"

for (const line of (await Bun.stdin.text()).split("\n").filter(Boolean)) {
  const { messages }: { messages: SessionMessageInfo[] } = JSON.parse(line)
  for (const row of projectTimeline({ isBusy: false, messages }).rows)
    if (row.type === "user") console.log(JSON.stringify(row))
}
