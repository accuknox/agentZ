// Deterministic OpenAI-compatible model for seeding v1 fixtures: streams a text
// reply, or calls the tool a user prompt names. Run by the agent image's Bun.
const calls = {
  DO_BASH: ["bash", { command: "printf migration-ok", description: "fixture" }],
  DO_TASK: ["task", { description: "child fixture", prompt: "Say child complete", subagent_type: "general" }],
}

Bun.serve({
  hostname: "0.0.0.0",
  port: 8080,
  async fetch(request) {
    const { messages } = await request.json()
    const last = messages.at(-1)
    const call = last.role === "user" && Object.entries(calls).find(([key]) => JSON.stringify(last.content).includes(key))
    const delta = call
      ? { role: "assistant", tool_calls: [{ index: 0, id: "call_fixture", type: "function", function: { name: call[1][0], arguments: JSON.stringify(call[1][1]) } }] }
      : { role: "assistant", content: "Fixture reply." }
    const chunk = (delta, finish_reason) =>
      `data: ${JSON.stringify({ id: "chatcmpl_fixture", object: "chat.completion.chunk", created: 0, model: "fake", choices: [{ index: 0, delta, finish_reason }] })}\n\n`
    const body = chunk(delta, null) + chunk({}, call ? "tool_calls" : "stop") + "data: [DONE]\n\n"
    return new Response(body, { headers: { "content-type": "text/event-stream" } })
  },
})
