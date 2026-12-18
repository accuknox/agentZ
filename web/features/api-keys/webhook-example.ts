import type { Workflow, WorkflowInputSchema } from "@/lib/gateway/client"

const formats = {
  email: "user@example.com",
  uri: "https://example.com",
  uuid: "123e4567-e89b-42d3-a456-426614174000",
  date: "2026-01-15",
  "date-time": "2026-01-15T12:00:00Z",
}

function exampleValue(input: WorkflowInputSchema) {
  const value = input.default ?? input.enum?.[0]
  if (value !== undefined) return value
  if (input.type === "boolean") return false
  if (input.type === "string") {
    if (input.format) return formats[input.format]
    return "example".padEnd(Math.min(input.minLength ?? 0, 64), "x").slice(0, input.maxLength)
  }

  const step = input.multipleOf ?? 1
  const lower =
    input.exclusiveMinimum === undefined
      ? Math.ceil((input.minimum ?? -Infinity) / step)
      : Math.floor(input.exclusiveMinimum / step) + 1
  const upper =
    input.exclusiveMaximum === undefined
      ? Math.floor((input.maximum ?? Infinity) / step)
      : Math.ceil(input.exclusiveMaximum / step) - 1
  return Number((Math.min(upper, Math.max(lower, 1)) * step).toPrecision(15))
}

export function webhookExample({
  inputs,
  arbitrary_json,
}: Pick<Workflow, "inputs" | "arbitrary_json">) {
  if (arbitrary_json) {
    const { default_payload = { message: "Hello" } } = arbitrary_json
    return JSON.stringify(default_payload, null, 2)
  }
  const values = Object.entries(inputs ?? {}).map(([name, input]) => [name, exampleValue(input)])
  return JSON.stringify(Object.fromEntries(values), null, 2)
}
