import { z } from "zod"
import type { RoleGrantInput } from "@/data/roles"

export const roleNameSchema = z
  .string()
  .min(1, "Enter a Role name.")
  .max(80, "Use 80 characters or fewer.")
  .refine((name) => name.trim() === name, "Remove leading or trailing spaces.")

export const roleEditorSchema = z.object({
  name: roleNameSchema,
  grants: z
    .array(z.custom<RoleGrantInput>())
    .max(1000, "This Role has too many Permission Grants."),
})
