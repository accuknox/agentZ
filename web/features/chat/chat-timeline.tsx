import { Shimmer } from "@/components/ai-elements/shimmer"
import { AgentPresence } from "@/components/interior/agent-presence"
import { NewItemsPill } from "@/components/interior/new-items-pill"
import { Button } from "@/components/ui/button"
import type { Activity, TimelineRow } from "@/features/transcript/timeline"
import { cn } from "@/lib/utils"
import { LegendList } from "@legendapp/list/react"
import { useMemo, type ComponentProps, type ReactNode } from "react"
import type { ChatNotice } from "./chat-composer"
import { useChatContext } from "./chat-context"
import { HistorySkeleton } from "./history-skeleton"
import { QuickTurnNav } from "./quick-turn-nav"
import { TimelineRowView } from "./timeline-row"
import type { HistoryPaging } from "./use-chat-session"
import type { MessageActorProfile, PendingTimelineRow } from "./use-timeline-rows"
import type { TimelineScroll } from "./use-timeline-scroll"

export const chatColumn = "mr-auto ml-auto max-w-3xl"
const transcriptColumn = cn(chatColumn, "w-[calc(100%-2rem)] in-data-browser-beside:mr-4")

export function chatActivityRow({
  motion,
  activity,
  showWork,
  waitingReason,
  notice,
}: {
  motion: Omit<ComponentProps<typeof AgentPresence>, "size">
  activity?: Activity
  showWork: boolean
  waitingReason?: string
  notice?: ChatNotice
}) {
  if (!waitingReason && (activity?.phase === "responding" || activity?.workShown)) return null
  let label = activity?.text ?? "Working"
  if (showWork && activity?.phase === "thinking") label = "Thinking"
  // Reserve the same height as a one-line answer with its action footer.
  return (
    <div className="flex min-h-15 items-start gap-2" role="status">
      <span className="flex shrink-0 motion-safe:animate-in motion-safe:duration-200 motion-safe:ease-out motion-safe:zoom-in-75">
        <AgentPresence {...motion} loop size={32} />
      </span>
      {waitingReason ? (
        <span className="min-w-0 text-sm leading-8 text-muted-foreground">
          {notice?.message ?? waitingReason}
        </span>
      ) : (
        <Shimmer className="min-w-0 truncate text-sm leading-8">{label}</Shimmer>
      )}
      {notice?.action && (
        <Button type="button" variant="outline" size="sm" onClick={notice.onClick}>
          {notice.action}
        </Button>
      )}
    </div>
  )
}

export function ChatTimeline({
  showStarter,
  visible,
  showHistorySkeleton,
  rows,
  timelineRows,
  activity,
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
  activity: ReactNode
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
  const last = timelineRows.at(-1)
  const streaming = last?.type === "assistant" && last.isStreaming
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
            <div className="absolute inset-0 overflow-hidden">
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
              className="h-full min-h-0 [scrollbar-gutter:stable_both-edges] overflow-x-hidden overscroll-y-contain [overflow-anchor:none]"
              contentContainerClassName="w-[calc(100%-var(--browser-preview-right,0px))]"
              data={
                activity
                  ? [...timelineRows, { type: "activity" as const, key: "activity" }]
                  : timelineRows
              }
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
                <div className={cn(transcriptColumn, "flex flex-col gap-4 pt-2 pb-4")}>
                  {children}
                </div>
              }
              maintainScrollAtEnd={
                timelineFollowing
                  ? {
                      animated: streaming && !activity && !reducedMotion,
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
                  {item.type === "activity" ? (
                    activity
                  ) : (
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
                  )}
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
          className="pointer-events-auto absolute bottom-2 left-1/2 z-20 -translate-x-1/2"
          onClick={jumpToLatest}
          size="icon"
          variant="outline"
        />
        {!showStarter && <QuickTurnNav rows={rows} jump={jump} />}
      </div>
    </div>
  )
}
