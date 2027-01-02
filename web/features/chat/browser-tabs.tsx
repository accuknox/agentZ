import { useLayoutEffect, useRef } from "react"
import { Globe, Plus, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { cn } from "@/lib/utils"
import { siteName } from "./browser-navigation"
import { useBrowserSession } from "./browser-session"

export function BrowserTabs() {
  const { tab, tabs, tabKey, controlling, select, action, openPage } = useBrowserSession()
  const activeTab = useRef<HTMLButtonElement>(null)
  useLayoutEffect(() => {
    activeTab.current?.scrollIntoView({ block: "nearest", inline: "nearest" })
  }, [tab?.id, tabs.length, controlling])
  if (!tab) return null
  return (
    <>
      <Tabs value={tab.id} onValueChange={select} className="min-w-0">
        <TabsList
          aria-label="Browser tabs"
          variant="plain"
          className="w-full scrollbar-none justify-start overflow-x-auto"
        >
          {tabs.map((item) => {
            const title = item.title || siteName(item.url) || "New tab"
            const active = item.id === tab.id
            return (
              <div
                key={tabKey(item.id)}
                role="presentation"
                className="group/tab relative flex max-w-48 min-w-24 shrink items-center"
              >
                <TabsTrigger
                  ref={active ? activeTab : undefined}
                  value={item.id}
                  title={`${title}\n${item.url}`}
                  className={cn("min-w-0 justify-start", controlling && "pr-7")}
                >
                  <Globe aria-hidden />
                  <span className="truncate">{title}</span>
                </TabsTrigger>
                {controlling ? (
                  <Button
                    aria-label={`Close ${title}`}
                    title="Close tab"
                    size="icon-xs"
                    variant="ghost"
                    tabIndex={active ? undefined : -1}
                    className={cn(
                      "absolute inset-y-0 right-1 z-10 my-auto size-5 text-muted-foreground",
                      !active && "opacity-0 group-hover/tab:opacity-100 pointer-coarse:hidden"
                    )}
                    onClick={() => void action({ operation: "close", tabId: item.id })}
                  >
                    <X />
                  </Button>
                ) : null}
              </div>
            )
          })}
        </TabsList>
      </Tabs>
      {controlling ? (
        <Button
          aria-label="New tab"
          title="New tab"
          size="icon-xs"
          variant="ghost"
          onClick={() => void openPage()}
        >
          <Plus />
        </Button>
      ) : null}
    </>
  )
}
