import { useReducedMotion } from "@/hooks/use-media-query"
import type { LegendListProps } from "@legendapp/list/react"
import { type LegendListRef } from "@legendapp/list/react"
import { useQueryClient } from "@tanstack/react-query"
import type { RefObject, Touch } from "react"
import { useLayoutEffect, useMemo, useRef, useState } from "react"
import type { ChatIdentity } from "./chat-context"
import { sessionInfoQueryOptions } from "./use-opencode-chat"

export type TimelineScroll = {
  timelineRef: RefObject<LegendListRef | null>
  timelineFollowing: boolean
  reading: boolean
  reducedMotion: boolean
  initialScroll?: ChatScroll
  initialAnchorIndex: number
  releaseFollow: () => void
  jumpToLatest: () => void
  events: Pick<
    LegendListProps,
    | "onMetricsChange"
    | "onLoad"
    | "onWheel"
    | "onKeyDown"
    | "onTouchStart"
    | "onTouchMove"
    | "onPointerDown"
    | "onScroll"
  >
}

type ChatScroll = {
  offset: number
  atEnd: boolean
  estimatedItemSize?: number
  anchor?: { key: string; viewOffset: number }
}

export function useTimelineScroll(
  { agentName, sessionId, workspaceId, userID }: ChatIdentity,
  timelineRows: { key: string }[]
) {
  const queryClient = useQueryClient()
  const reducedMotion = useReducedMotion()

  const timelineRef = useRef<LegendListRef>(null)
  const timelineLoadedRef = useRef(false)
  const scrollKey = useMemo(
    () => ["chatScroll", workspaceId, agentName, userID, sessionId],
    [workspaceId, agentName, userID, sessionId]
  )
  const [initialScroll] = useState(() => queryClient.getQueryData<ChatScroll>(scrollKey))
  const scrollRef = useRef(initialScroll)
  const timelineHeaderHeightRef = useRef(0)
  const timelineFooterHeightRef = useRef(0)
  const followingRef = useRef(initialScroll?.atEnd ?? true)
  const [position, setPosition] = useState<"following" | "detached" | "reading">(
    initialScroll?.atEnd === false ? "reading" : "following"
  )
  const touchStart = useRef<Touch | undefined>(undefined)
  const scrollFrameRef = useRef<number | undefined>(undefined)
  const releaseFollow = () => {
    if (!followingRef.current) return
    const node = timelineRef.current?.getScrollableNode()
    if (!node || node.scrollHeight <= node.clientHeight) return
    followingRef.current = false
    setPosition("detached")
    if (scrollFrameRef.current !== undefined) cancelAnimationFrame(scrollFrameRef.current)
    // Cancel a smooth follow before native wheel/key navigation takes over.
    node.scrollTo({ top: node.scrollTop, behavior: "instant" })
  }

  useLayoutEffect(
    () => () => {
      if (scrollFrameRef.current !== undefined) cancelAnimationFrame(scrollFrameRef.current)
      if (!sessionId || !scrollRef.current) return
      const info = sessionInfoQueryOptions(agentName, workspaceId, sessionId)
      // Logout clears metadata first. Cleanup must not recreate a cleared cache.
      if (!queryClient.getQueryData(info.queryKey)) return
      const state = timelineRef.current?.getState()
      const [size] = Object.values(state?.getAverageItemSizes() ?? {})
      const key =
        state && [...state.sizes.keys()].find((key) => state.indexByKey(key) === state.start)
      queryClient.setQueryData<ChatScroll>(scrollKey, {
        ...scrollRef.current,
        atEnd: followingRef.current,
        estimatedItemSize: size?.average,
        // Pixel offsets depend on the list's estimates. Preserve the visible
        // row and its position when measurements change between visits.
        anchor:
          state && key
            ? {
                key,
                viewOffset:
                  (state.positionByKey(key) ?? 0) +
                  timelineHeaderHeightRef.current -
                  scrollRef.current.offset,
              }
            : undefined,
      })
    },
    [agentName, queryClient, scrollKey, sessionId, workspaceId]
  )

  const initialAnchorIndex = initialScroll?.anchor
    ? timelineRows.findIndex((row) => row.key === initialScroll.anchor?.key)
    : -1

  const events: TimelineScroll["events"] = {
    onMetricsChange: ({ headerSize, footerSize }) => {
      timelineHeaderHeightRef.current = headerSize
      const grew = footerSize > timelineFooterHeightRef.current
      timelineFooterHeightRef.current = footerSize
      if (!grew || !followingRef.current || !timelineLoadedRef.current) return
      // The list must measure its new footer before following it.
      follow(false)
    },
    onLoad: () => {
      timelineLoadedRef.current = true
      const node = timelineRef.current?.getScrollableNode()
      if (!node) return
      // Align with measured DOM geometry before the list is revealed.
      if (followingRef.current) node.scrollTop = node.scrollHeight
      else if (initialScroll?.atEnd === false && initialAnchorIndex < 0)
        node.scrollTop = initialScroll.offset
      scrollRef.current = { offset: node.scrollTop, atEnd: followingRef.current }
    },
    onWheel: (event) => {
      if (!followingRef.current || event.ctrlKey || event.deltaY >= 0) return
      const node = timelineRef.current?.getScrollableNode()
      if (!node || node.scrollHeight <= node.clientHeight) return
      // A nested code block owns wheel input while it can scroll.
      let target = event.target instanceof Element ? event.target : null
      while (target && target !== node) {
        const css = getComputedStyle(target)
        if (
          (css.overflowY === "auto" || css.overflowY === "scroll") &&
          (target.scrollTop > 0 ||
            css.overscrollBehaviorY === "contain" ||
            css.overscrollBehaviorY === "none")
        )
          return
        target = target.parentElement
      }
      releaseFollow()
    },
    onKeyDown: (event) => {
      const target = event.target
      if (
        target instanceof HTMLElement &&
        (target.isContentEditable || target.closest("input, textarea, select"))
      )
        return
      if (["ArrowUp", "PageUp", "Home"].includes(event.key)) releaseFollow()
    },
    onTouchStart: (event) => {
      touchStart.current = event.touches[0]
    },
    onTouchMove: (event) => {
      const start = touchStart.current
      const touch = event.touches[0]
      if (!start || !touch || event.touches.length !== 1) return
      if (touch.clientY - start.clientY > Math.abs(touch.clientX - start.clientX)) releaseFollow()
    },
    onPointerDown: (event) => {
      const node = timelineRef.current?.getScrollableNode()
      if (node && event.clientX >= node.getBoundingClientRect().left + node.clientWidth)
        releaseFollow()
    },
    onScroll: () => {
      // Ignore estimated offsets until measured layout is ready.
      if (!timelineLoadedRef.current) return
      const node = timelineRef.current?.getScrollableNode()
      if (!node) return
      const remaining = node.scrollHeight - node.clientHeight - node.scrollTop
      const scrolledDown = node.scrollTop > (scrollRef.current?.offset ?? node.scrollTop)
      if (!followingRef.current && remaining < 1 && scrolledDown) {
        followingRef.current = true
        setPosition("following")
      }
      // A small scroll must not be swallowed by the composer collapsing.
      if (!followingRef.current && position !== "reading" && remaining > 48) setPosition("reading")
      scrollRef.current = { offset: node.scrollTop, atEnd: followingRef.current }
    },
  }
  function follow(animated: boolean) {
    followingRef.current = true
    setPosition("following")
    if (scrollFrameRef.current !== undefined) cancelAnimationFrame(scrollFrameRef.current)
    scrollFrameRef.current = requestAnimationFrame(() => {
      if (followingRef.current) void timelineRef.current?.scrollToEnd({ animated })
    })
  }
  return {
    followSubmission: () => follow(false),
    scroll: {
      timelineRef,
      timelineFollowing: position === "following",
      reading: position === "reading",
      reducedMotion,
      initialScroll,
      initialAnchorIndex,
      releaseFollow,
      jumpToLatest: () => follow(!reducedMotion),
      events,
    } satisfies TimelineScroll,
  }
}
