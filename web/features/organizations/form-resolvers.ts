import { zodResolver } from "@hookform/resolvers/zod"
import { z } from "zod"
import {
  teamFormSchema,
  organizationNameInputSchema,
  workspaceNameSchema,
} from "@/lib/validation/organization"

export const workspaceFormSchema = z.object({ name: workspaceNameSchema })
export const resolveWorkspace = zodResolver(workspaceFormSchema)
export const resolveOrganization = zodResolver(organizationNameInputSchema)
export const resolveTeam = zodResolver(teamFormSchema)
