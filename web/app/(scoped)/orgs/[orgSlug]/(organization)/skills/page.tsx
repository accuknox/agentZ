import { RememberRoute } from "@/data/route-memory"
import { resourceLabels } from "@/lib/resource-labels"
import { ScopedResourcePage } from "@/components/scoped-resource-page"
import { SkillsClient, SkillsSkeleton } from "@/features/skills/skills-client"

export const metadata = { title: "Skills" }

export default function OrganizationSkillsPage({
  params,
  searchParams,
}: PageProps<"/orgs/[orgSlug]/skills">) {
  return (
    <ScopedResourcePage
      fallback={<SkillsSkeleton workspace={false} />}
      params={params}
      searchParams={searchParams}
      resource="skills"
      title={resourceLabels.skill.collection}
    >
      {(scope) => (
        <>
          <RememberRoute />
          <SkillsClient
            agents={[]}
            canCreateImmutable={scope.capabilities.create}
            canReadImmutable={scope.capabilities.read}
            clusters={scope.clusters}
            pageScope={scope.pageScope}
            scope={{ organizationId: scope.organizationId, installationId: scope.installationId }}
          />
        </>
      )}
    </ScopedResourcePage>
  )
}
