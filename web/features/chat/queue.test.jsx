import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { ChatContext } from "./chat-context"
import { ChatQueue } from "./queue"

test("a delayed steer stays visible and locked in a collapsed queue", () => {
  const queued = {
    author: { id: "other" },
    content: { text: "Waiting", attachments: [] },
    state: "queued",
  }
  const delayed = {
    ...queued,
    id: "late",
    author: { id: "me" },
    delivery: "steer",
    state: "sending",
    message_id: "msg_late",
    error: "Delivery is unconfirmed.",
  }
  const items = [...[1, 2, 3].map((id) => ({ ...queued, id })), delayed]
  const html = renderToStaticMarkup(
    <ChatContext value={{ userID: "me" }}>
      <ChatQueue items={items} submissions={[]} />
    </ChatContext>
  )
  expect(html).toContain("Show all 4 queued")
  expect(html).toContain(delayed.error)
  expect(html).toContain("Checking delivery")
  expect(html).not.toContain("not sent")
  expect(html).not.toContain("Retry")
  expect(html).not.toContain("Remove queued message")
})
