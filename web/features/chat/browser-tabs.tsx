import { Plus, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { siteName } from "./browser-navigation"
import { useBrowserSession } from "./browser-session"

export function BrowserTabs() {
  const { tab, tabs, controlling, busy, select, action, openPage } = useBrowserSession()
  if (!tab || (tabs.length < 2 && !controlling)) return null
  return (
    <div className="flex shrink-0 items-center gap-1 px-3 pt-2">
      <Tabs value={tab.id} onValueChange={select} className="min-w-0 flex-1">
        <TabsList
          aria-label="Browser tabs"
          className="w-full scrollbar-none justify-start overflow-x-auto"
        >
          {tabs.map((item) => (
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
              <span className="truncate text-xs">
                {item.private ? "Private" : item.title || siteName(item.url) || "New tab"}
              </span>
            </TabsTrigger>
          ))}
        </TabsList>
      </Tabs>
      {controlling ? (
        <>
          <Button
            aria-label="Close tab"
            title="Close tab"
            size="icon-sm"
            variant="ghost"
            disabled={busy}
            onClick={() => void action({ operation: "close" })}
          >
            <X />
          </Button>
          <Button
            aria-label="New tab"
            title="New tab"
            size="icon-sm"
            variant="ghost"
            disabled={busy}
            onClick={() => void openPage()}
          >
            <Plus />
          </Button>
        </>
      ) : null}
    </div>
  )
}
