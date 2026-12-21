import { NewItemsPill } from "@/components/interior/new-items-pill"
import { HistorySkeleton } from "./history-skeleton"
import type { TimelineRow } from "@/features/transcript/timeline"
import { cn } from "@/lib/utils"
import { LegendList } from "@legendapp/list/react"
import { useMemo, type ReactNode } from "react"
import { useChatContext } from "./chat-context"
import styles from "./composer.module.css"
import { QuickTurnNav } from "./quick-turn-nav"
import { TimelineRowView } from "./timeline-row"
import type { HistoryPaging } from "./use-chat-session"
import type { MessageActorProfile, PendingTimelineRow } from "./use-timeline-rows"
import type { TimelineScroll } from "./use-timeline-scroll"

export const chatColumn = "mr-auto ml-auto max-w-3xl"
const transcriptColumn = cn(chatColumn, "w-[calc(100%-2rem)] in-data-browser-beside:mr-4")

export function ChatTimeline({
  showStarter,
  visible,
  showHistorySkeleton,
  rows,
  timelineRows,
  actorProfiles,
  live,
  isBusy,
  waiting,
  handleRevert,
  revertDisabled,
  paging,
  scroll,
  children,
}: {
  showStarter: boolean
  visible: boolean
  showHistorySkeleton: boolean
  rows: TimelineRow[]
  timelineRows: (TimelineRow | PendingTimelineRow)[]
  actorProfiles: Map<string, MessageActorProfile>
  live: boolean
  isBusy: boolean
  waiting: boolean
  handleRevert: (messageID: string) => void
  revertDisabled: boolean
  paging: HistoryPaging
  scroll: TimelineScroll
  children: ReactNode
}) {
  const { agentName, workspaceId, sessionId } = useChatContext()
  const { hasEarlierMessages, isLoadingEarlier, loadEarlier } = paging
  const {
    reducedMotion,
    timelineRef,
    initialScroll,
    initialAnchorIndex,
    timelineFollowing,
    releaseFollow,
    jumpToLatest,
    events,
  } = scroll
  const timelineExtra = useMemo(() => [actorProfiles, live] as const, [actorProfiles, live])
  function jump(index: number) {
    const viewport = timelineRef.current?.getScrollableNode()
    if (!viewport || viewport.scrollHeight <= viewport.clientHeight + 1) return
    releaseFollow()
    void timelineRef.current?.scrollToIndex({ animated: !reducedMotion, index, viewOffset: 24 })
  }
  return (
    <div className={cn("relative min-h-0 flex-1", showStarter && "pointer-events-none opacity-0")}>
      {visible && !showStarter ? (
        <div className="relative h-full" aria-busy={showHistorySkeleton}>
          {showHistorySkeleton ? (
            <div
              className={cn(
                styles.historyLoading,
                "absolute inset-0 [scrollbar-gutter:stable] overflow-y-auto"
              )}
            >
              <div className="w-[calc(100%-var(--browser-preview-right,0px))]">
                <HistorySkeleton />
              </div>
            </div>
          ) : null}
          {!showHistorySkeleton ? (
            <LegendList
              aria-label="Chat transcript"
              role="region"
              tabIndex={0}
              className={cn(
                styles.historyReady,
                "h-full min-h-0 [scrollbar-gutter:stable] overflow-x-hidden overscroll-y-contain [overflow-anchor:none]"
              )}
              contentContainerClassName="w-[calc(100%-var(--browser-preview-right,0px))]"
              data={timelineRows}
              // Leave capacity for short rows when earlier turns are loaded.
              estimatedItemSize={Math.min(initialScroll?.estimatedItemSize ?? 48, 48)}
              extraData={timelineExtra}
              initialScrollAtEnd={initialScroll?.atEnd ?? true}
              initialScrollOffset={initialAnchorIndex < 0 ? initialScroll?.offset : undefined}
              initialScrollIndex={
                initialAnchorIndex >= 0
                  ? {
                      index: initialAnchorIndex,
                      viewOffset: initialScroll?.anchor?.viewOffset,
                    }
                  : undefined
              }
              keyExtractor={(row) => row.key}
              recycleItems={false}
              ListHeaderComponent={
                hasEarlierMessages ? (
                  <div className={cn(transcriptColumn, "pt-4 pb-2")}>
                    <button
                      className="w-full py-1.5 text-xs text-muted-foreground hover:text-foreground disabled:cursor-default"
                      disabled={isLoadingEarlier}
                      onClick={() => void loadEarlier()}
                      type="button"
                    >
                      {isLoadingEarlier ? "Loading earlier turns…" : "Load earlier turns"}
                    </button>
                  </div>
                ) : (
                  <div className="h-4" />
                )
              }
              ListFooterComponent={
                <div
                  className={cn(transcriptColumn, "flex flex-col gap-4 pt-2")}
                  style={{ paddingBottom: "calc(var(--chat-composer-height, 0px) + 16px)" }}
                >
                  {children}
                </div>
              }
              maintainScrollAtEnd={
                timelineFollowing
                  ? {
                      animated: isBusy && !reducedMotion,
                      on: { dataChange: true, itemLayout: true, layout: true },
                    }
                  : false
              }
              maintainScrollAtEndThreshold={1}
              maintainVisibleContentPosition={{ data: true, size: true }}
              {...events}
              ref={timelineRef}
              renderItem={({ item }) => (
                <div
                  className={cn(transcriptColumn, item.type === "checkpoint" ? "pb-1.5" : "pb-2")}
                >
                  <TimelineRowView
                    workActive={isBusy && !waiting}
                    agentName={agentName}
                    actorProfiles={actorProfiles}
                    asleep={!live}
                    onRevert={handleRevert}
                    revertDisabled={revertDisabled}
                    row={item}
                    workspaceId={workspaceId}
                  />
                </div>
              )}
            />
          ) : null}
        </div>
      ) : null}
      <div className="pointer-events-none absolute inset-y-0 right-[var(--browser-preview-right,0px)] left-0">
        <NewItemsPill
          visible={!timelineFollowing && !showStarter}
          latestId={rows.findLast((row) => row.type === "user" || row.type === "assistant")?.key}
          scope={sessionId ?? "new"}
          className="pointer-events-auto absolute left-1/2 z-20 -translate-x-1/2"
          style={{ bottom: "calc(var(--chat-composer-height, 0px) + 8px)" }}
          onClick={jumpToLatest}
          size="icon"
          variant="outline"
        />
        {!showStarter && <QuickTurnNav rows={rows} jump={jump} />}
      </div>
    </div>
  )
}
