import "server-only"
import { cacheLife, cacheTag } from "next/cache"
import { privateCall } from "./gateway"
import { allPages } from "@/lib/gateway/call"
import { listSkills, type Error, type Skill } from "@/lib/gateway/client"
import { skillsTag } from "@/data/cache"

type ListImmutableSkillResponse =
  { skills: Skill[]; error: undefined } | { skills: undefined; error: Error }

export async function listImmutableSkillsCachedQuery(
  workspaceId?: string,
  organizationId?: string
): Promise<ListImmutableSkillResponse> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(skillsTag, `${skillsTag}:${workspaceId ?? "organization"}`)

  const call = privateCall(workspaceId, organizationId)
  const { data, error } = await allPages(
    (query) => listSkills({ ...call, query }),
    (page) => page.skills
  )
  return error ? { error, skills: undefined } : { skills: data, error: undefined }
}
