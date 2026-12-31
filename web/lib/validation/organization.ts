import * as z from "zod"

const organizationNameSchema = z
  .string()
  .min(1, "Enter an Organization name.")
  .max(100, "Use 100 characters or fewer.")
  .refine((name) => name.trim() === name, {
    message: "Remove leading or trailing spaces.",
  })
export const organizationNameInputSchema = z.object({
  name: organizationNameSchema,
})
export const teamFormSchema = z.object({
  name: z
    .string()
    .min(1, "Enter a Team name.")
    .max(100, "Use 100 characters or fewer.")
    .refine((name) => name.trim() === name, "Remove leading or trailing spaces."),
  memberIds: z.array(z.string().min(1)).min(1, "Select at least one active Member.").max(1_000),
  roleIds: z.array(z.string().min(1)).max(1_000),
  updatedAt: z.string().optional(),
})
export const socialAdmissionFormSchema = z
  .object({
    enabled: z.boolean(),
    githubEnabled: z.boolean(),
    githubOrganizations: z.array(
      z
        .string()
        .trim()
        .regex(/^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$/)
        .or(z.literal(""))
    ),
    githubTeams: z.array(
      z
        .string()
        .trim()
        .regex(/^[a-z0-9]+(?:-[a-z0-9]+)*$/)
        .or(z.literal(""))
    ),
    googleDomains: z.array(
      z
        .string()
        .trim()
        .toLowerCase()
        .regex(/^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)+$/)
    ),
    googleEnabled: z.boolean(),
    roleIds: z.array(z.string().min(1)),
    teamIds: z.array(z.string().min(1)),
  })
  .superRefine((data, ctx) => {
    if (data.githubEnabled && data.githubOrganizations.length !== data.githubTeams.length) {
      ctx.addIssue({ code: "custom", message: "GitHub rules are incomplete." })
    }
    if (data.githubEnabled) {
      data.githubOrganizations.forEach((organization, index) => {
        if (organization) return
        ctx.addIssue({
          code: "custom",
          message: "Enter an Organization for every GitHub rule.",
          path: ["githubOrganizations", index],
        })
      })
    }
    if (data.enabled && data.roleIds.length + data.teamIds.length === 0) {
      ctx.addIssue({ code: "custom", message: "Select at least one default Role or Team." })
    }
    if (data.enabled && !data.googleEnabled && !data.githubEnabled) {
      ctx.addIssue({ code: "custom", message: "Enable Google or GitHub." })
    }
    if (data.enabled && data.googleEnabled && data.googleDomains.length === 0) {
      ctx.addIssue({
        code: "custom",
        message: "Add at least one Google email domain.",
        path: ["googleDomains"],
      })
    }
    if (data.enabled && data.githubEnabled && data.githubOrganizations.length === 0) {
      ctx.addIssue({
        code: "custom",
        message: "Add at least one GitHub rule.",
        path: ["githubOrganizations"],
      })
    }
  })

export const clusterFormSchema = z.object({
  id: z.uuidv4().toLowerCase(),
  name: z.string().trim().min(1, "Enter a cluster name.").max(100, "Use 100 characters or fewer."),
})

export const workspaceNameSchema = z
  .string()
  .trim()
  .min(1, "Enter a Workspace name.")
  .max(100, "Use 100 characters or fewer.")
