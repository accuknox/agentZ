import { z } from "zod"

import type { AgentTool } from "./gateway/client/types.gen"

const inputTypes = {
  string: z.string(),
  number: z.number(),
  integer: z.int(),
  boolean: z.boolean(),
  json: z.json(),
}

/** The strict input schema an uploaded script declares. */
export function scriptInput(tool: AgentTool) {
  return z.strictObject(
    Object.fromEntries(
      tool.inputs.map((input) => {
        const schema = inputTypes[input.type]
        return [
          input.name,
          (input.required ? schema : schema.optional()).describe(input.description),
        ]
      })
    )
  )
}
