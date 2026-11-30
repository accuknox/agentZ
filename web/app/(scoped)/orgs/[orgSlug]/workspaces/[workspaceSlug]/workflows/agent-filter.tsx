"use client"

import { useTransition } from "react"
import type { Route } from "next"
import { usePathname } from "next/navigation"
import { useRouter } from "@bprogress/next/app"
import { AgentAvatar } from "@/components/interior/agent-presence"
import type { Agent } from "@/lib/gateway/client"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

const all = "all"

export function AgentFilter({ agents, selected }: { agents: Agent[]; selected?: string }) {
  const pathname = usePathname()
  const router = useRouter()
  const [pending, startTransition] = useTransition()

  return (
    <Select
      value={selected ?? all}
      onValueChange={(value) =>
        startTransition(() =>
          router.push(
            (value === all
              ? pathname
              : `${pathname}?agent_name=${encodeURIComponent(value)}`) as Route
          )
        )
      }
      disabled={pending}
    >
      <SelectTrigger aria-label="Agent" className="h-8 w-full rounded-md sm:w-64">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value={all}>All agents</SelectItem>
        {agents.map((agent) => (
          <SelectItem key={agent.name} value={agent.name}>
            <AgentAvatar appearance={agent.appearance} />
            {agent.name}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}
