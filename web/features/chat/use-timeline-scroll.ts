import { useReducedMotion } from "@/hooks/use-media-query"
import type { LegendListProps } from "@legendapp/list/react"
import { type LegendListRef } from "@legendapp/list/react"
import { queryOptions, useQueryClient } from "@tanstack/react-query"
import type { RefObject } from "react"
import { useLayoutEffect, useMemo, useRef, useState } from "react"
import type { ChatIdentity } from "./chat-context"
import { sessionInfoQueryOptions } from "./use-opencode-chat"

export type TimelineScroll = {
  timelineRef: RefObject<LegendListRef | null>
  timelineFollowing: boolean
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
  timelineRows: { key: string }[],
  showStarter: boolean
) {
  const queryClient = useQueryClient()
  const reducedMotion = useReducedMotion()

  const timelineRef = useRef<LegendListRef>(null)
  const timelineLoadedRef = useRef(false)
  const scrollQuery = useMemo(
    () =>
      queryOptions({
        queryKey: ["chatScroll", workspaceId, agentName, userID, sessionId],
      }),
    [workspaceId, agentName, userID, sessionId]
  )
  const [initialScroll] = useState(() => queryClient.getQueryData<ChatScroll>(scrollQuery.queryKey))
  const scrollRef = useRef(initialScroll)
  const timelineHeaderHeightRef = useRef(0)
  const timelineFooterHeightRef = useRef(0)
  const followingRef = useRef(initialScroll?.atEnd ?? true)
  const [timelineFollowing, setTimelineFollowing] = useState(initialScroll?.atEnd ?? true)
  const scrollFrameRef = useRef<number | undefined>(undefined)
  const releaseFollow = () => {
    followingRef.current = false
    setTimelineFollowing(false)
    if (scrollFrameRef.current !== undefined) cancelAnimationFrame(scrollFrameRef.current)
    const node = timelineRef.current?.getScrollableNode()
    // Cancel a smooth follow before native wheel/key navigation takes over.
    if (node) node.scrollTo({ top: node.scrollTop, behavior: "instant" })
  }

  const composerDock = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const dock = composerDock.current
    const root = dock?.parentElement
    if (!dock || !root || showStarter) return
    // Restore the list against its final footer inset before the first paint.
    let height = Math.ceil(dock.getBoundingClientRect().height)
    let publishedHeight = height
    root.style.setProperty("--chat-composer-height", `${height}px`)
    const publishHeight = () => {
      // CSS owns intermediate geometry. Publish the inset once it settles.
      const transitioning = dock
        .getAnimations({ subtree: true })
        .some(
          (animation) =>
            animation instanceof CSSTransition &&
            animation.playState === "running" &&
            (animation.transitionProperty === "padding-bottom" ||
              animation.transitionProperty === "grid-template-rows")
        )
      if (transitioning || height === publishedHeight) return
      if (height < publishedHeight && !followingRef.current) {
        const node = timelineRef.current?.getScrollableNode()
        // Keep the distance from the end when the footer shrinks, before
        // the browser can clamp the user's small upward scroll to the end.
        if (node) node.scrollTop -= publishedHeight - height
      }
      publishedHeight = height
      root.style.setProperty("--chat-composer-height", `${height}px`)
    }
    const observer = new ResizeObserver(([entry]) => {
      const box = entry?.borderBoxSize[0]
      if (!box) return
      height = Math.ceil(box.blockSize)
      publishHeight()
    })
    observer.observe(dock)
    dock.addEventListener("transitionend", publishHeight)
    dock.addEventListener("transitioncancel", publishHeight)
    return () => {
      observer.disconnect()
      dock.removeEventListener("transitionend", publishHeight)
      dock.removeEventListener("transitioncancel", publishHeight)
    }
  }, [showStarter])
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
      queryClient.setQueryData<ChatScroll>(scrollQuery.queryKey, {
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
    [agentName, queryClient, scrollQuery.queryKey, sessionId, workspaceId]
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
      if (scrollFrameRef.current !== undefined) cancelAnimationFrame(scrollFrameRef.current)
      scrollFrameRef.current = requestAnimationFrame(() => {
        if (followingRef.current)
          void timelineRef.current?.scrollToEnd({ animated: !reducedMotion })
      })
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
      if (event.ctrlKey || event.deltaY >= 0) return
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
    onTouchMove: releaseFollow,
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
      const atEnd = Math.ceil(node.scrollTop + node.clientHeight) >= node.scrollHeight
      const scrolledDown = node.scrollTop > (scrollRef.current?.offset ?? node.scrollTop)
      if (!followingRef.current && atEnd && scrolledDown) {
        followingRef.current = true
        setTimelineFollowing(true)
      }
      scrollRef.current = { offset: node.scrollTop, atEnd: followingRef.current }
    },
  }
  function followSubmission() {
    followingRef.current = true
    setTimelineFollowing(true)
    if (scrollFrameRef.current !== undefined) cancelAnimationFrame(scrollFrameRef.current)
    scrollFrameRef.current = requestAnimationFrame(() => {
      if (followingRef.current) void timelineRef.current?.scrollToEnd({ animated: false })
    })
  }
  function jumpToLatest() {
    followingRef.current = true
    setTimelineFollowing(true)
    scrollFrameRef.current = requestAnimationFrame(() => {
      void timelineRef.current?.scrollToEnd({
        animated: !reducedMotion,
      })
    })
  }
  return {
    composerDock,
    followSubmission,
    scroll: {
      timelineRef,
      timelineFollowing,
      reducedMotion,
      initialScroll,
      initialAnchorIndex,
      releaseFollow,
      jumpToLatest,
      events,
    } satisfies TimelineScroll,
  }
}
