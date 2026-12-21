import { Spinner } from "@/components/ui/spinner"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import type { useBrowser } from "./use-browser"

export function BrowserTabs({ tab, tabs, select }: ReturnType<typeof useBrowser>) {
  if (!tab || tabs.length < 2) return null
  return (
    <Tabs value={tab.id} onValueChange={select} className="mb-2 shrink-0">
      <TabsList
        aria-label="Browser tabs"
        className="w-full scrollbar-none justify-start overflow-x-auto"
      >
        {tabs.map((item) => {
          const host = URL.canParse(item.url) ? new URL(item.url).host : ""
          return (
            <TabsTrigger
              key={item.id}
              value={item.id}
              title={item.url}
              className="max-w-48 min-w-24"
              onFocus={(event) =>
                event.currentTarget.scrollIntoView({ block: "nearest", inline: "nearest" })
              }
            >
              {item.loading ? <Spinner className="size-3" /> : null}
              <span className="truncate text-xs">{item.title || host || "New tab"}</span>
            </TabsTrigger>
          )
        })}
      </TabsList>
    </Tabs>
  )
}
