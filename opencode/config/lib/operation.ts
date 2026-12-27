import { createHash } from "node:crypto"
import type { ToolContext } from "@opencode/plugin/promise/tool"

/** A repeatable UUIDv8 for one write, including multi-write prompt schedule tools. */
export function operationID(context: Pick<ToolContext, "messageID" | "id">, action: string) {
  const bytes = createHash("sha256")
    .update(JSON.stringify([context.messageID, context.id, action]))
    .digest()
  bytes[6] = (bytes.readUInt8(6) & 0x0f) | 0x80
  bytes[8] = (bytes.readUInt8(8) & 0x3f) | 0x80
  return [
    bytes.toString("hex", 0, 4),
    bytes.toString("hex", 4, 6),
    bytes.toString("hex", 6, 8),
    bytes.toString("hex", 8, 10),
    bytes.toString("hex", 10, 16),
  ].join("-")
}
