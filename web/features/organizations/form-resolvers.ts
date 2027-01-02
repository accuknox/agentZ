import { zodResolver } from "@hookform/resolvers/zod"
import { z } from "zod"
import {
  clusterFormSchema,
  teamFormSchema,
  organizationNameInputSchema,
  workspaceNameSchema,
} from "@/lib/validation/organization"

export const workspaceFormSchema = z.object({ name: workspaceNameSchema })
export const resolveWorkspace = zodResolver(workspaceFormSchema)
export const resolveOrganization = zodResolver(organizationNameInputSchema)
export const resolveCluster = zodResolver(clusterFormSchema)
export const resolveTeam = zodResolver(teamFormSchema)
