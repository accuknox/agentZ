import "server-only"

import { gatewayQuery } from "./gateway"
import { allPages } from "@/lib/gateway/call"
import { listSkills, type Error, type Skill } from "@/lib/gateway/client"
import { skillsTag } from "@/data/cache"

type ListImmutableSkillResponse =
  { skills: Skill[]; error: undefined } | { skills: undefined; error: Error }

export async function listImmutableSkillsCachedQuery(
  workspaceId?: string
): Promise<ListImmutableSkillResponse> {
  "use cache: private"

  const call = gatewayQuery(workspaceId, skillsTag)
  const { data, error } = await allPages(
    (query) => listSkills({ ...call, query: query }),
    (page) => page.skills
  )
  return error ? { error, skills: undefined } : { skills: data, error: undefined }
}
