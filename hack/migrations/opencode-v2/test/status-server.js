// Stands in for `opencode serve` and reports full progress before "completed",
// to prove the migration step waits for "completed" itself.
const running = { status: "running", progress: { label: "Migrating sessions", numerator: 7, denominator: 7 } }
const replies = [[503, { code: "service_starting" }], [200, running], [200, running], [200, { status: "completed" }]]
let served = 0

Bun.serve({
  hostname: "127.0.0.1",
  port: 4096,
  fetch() {
    const [status, body] = replies[Math.min(served++, replies.length - 1)]
    return Response.json(body, { status })
  },
})
