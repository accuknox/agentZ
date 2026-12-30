"use client"

import { useEffectEvent, useLayoutEffect } from "react"

/** Next hides cached routes with Activity, which disconnects layout effects but keeps state. */
export function useOnHide(reset: () => void) {
  const onHide = useEffectEvent(reset)
  useLayoutEffect(() => () => onHide(), [])
}
