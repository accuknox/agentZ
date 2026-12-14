import { zodResolver } from "@hookform/resolvers/zod"
import { roleEditorSchema } from "./schema"

export const resolveRole = zodResolver(roleEditorSchema)
