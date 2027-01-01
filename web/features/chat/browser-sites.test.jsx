import { expect, test } from "bun:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderToStaticMarkup } from "react-dom/server"
import { BrowserSites, browserLoginsQueryOptions, browserSitesQueryOptions } from "./browser-sites"

const props = { workspaceId: "ws", agentName: "scout", sessionId: "chat" }

function render(sites, logins) {
  const client = new QueryClient()
  client.setQueryData(browserSitesQueryOptions(props).queryKey, sites)
  if (logins) client.setQueryData(browserLoginsQueryOptions("ws", "scout").queryKey, logins)
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <BrowserSites {...props} />
    </QueryClientProvider>
  )
}

test("site data shows assigned logins beside their exact host without claiming a sign-in", () => {
  const login = { key: "tickets-login", type: "login", hosts: ["tickets.test"] }
  const html = render(
    ["https://tickets.test", "https://news.tickets.test", "http://localhost:3000"],
    [login]
  )
  expect(html).toContain("tickets.test")
  expect(html).toContain("http://localhost:3000")
  expect(html.match(/tickets-login/g)).toHaveLength(1)
  expect(html).not.toMatch(/signed in/i)
})

test("site data renders without access to Secrets", () => {
  const html = render(["https://tickets.test"])
  expect(html).toContain("tickets.test")
  expect(html).not.toContain("Saved login")
})

test("an empty profile says so", () => {
  expect(render([])).toContain("No site data")
})
