import { z } from "zod"

const zMessages = z.object({
  data: z.array(z.object({ metadata: z.record(z.string(), z.unknown()).optional() })),
})
const zForm = z.object({ data: z.object({ state: z.object({ status: z.string() }) }) })

/** Calls the OpenCode server this plugin runs in, for what the plugin API does not offer. */
function opencode(method: "GET" | "POST" | "DELETE", path: string, body?: object) {
  const authorization = `Basic ${btoa(`opencode:${process.env.OPENCODE_PASSWORD}`)}`
  return fetch(`http://127.0.0.1:4096/api/session/${path}`, {
    method,
    headers: { authorization, "content-type": "application/json" },
    body: body && JSON.stringify(body),
    signal: AbortSignal.timeout(5000),
  })
}

/** Where to open the chat in AgentZ, if any of it was written in an OpenCode client. */
async function chatURL(session: string) {
  const response = await opencode("GET", `${session}/message?type=user&order=desc&limit=20`)
  const { data } = zMessages.parse(await response.json())
  const urls = data.map(({ metadata }) => metadata?.["agentz.dev/chat-url"])
  return urls.find((url) => typeof url === "string")
}

/** Links someone in an OpenCode client to the chat in AgentZ, where they can use the browser. */
export class HelpLink {
  private constructor(private readonly form: string) {}

  static async offer(session: string, id: string, site: string) {
    const url = await chatURL(session)
    if (!url) return
    const form = `frm_${id}`
    const response = await opencode("POST", `${session}/form`, {
      id: form,
      title: `${site} needs you`,
      fields: [
        {
          key: "chat",
          type: "external",
          url,
          title: "Open this chat in AgentZ",
          description:
            "Sign in or verify in the browser there. The agent continues on its own afterwards.",
        },
      ],
    })
    // A repeated call finds the form it made before.
    if (!response.ok && response.status !== 409) throw new Error(`HTTP ${response.status}`)
    return new HelpLink(`${session}/form/${form}`)
  }

  async dismissed() {
    const response = await opencode("GET", this.form)
    if (!response.ok) return false
    return zForm.parse(await response.json()).data.state.status === "cancelled"
  }

  async withdraw() {
    const response = await opencode("DELETE", this.form)
    // Someone may have confirmed or dismissed it already.
    if (!response.ok && response.status !== 409) throw new Error(`HTTP ${response.status}`)
  }
}
