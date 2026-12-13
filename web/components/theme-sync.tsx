"use client"

import * as React from "react"
import { useTheme } from "next-themes"
import type { ThemePreference } from "@/data/user-preferences"

/** ThemeSync applies the signed-in user's saved theme inside the app shell. */
export function ThemeSync({ theme }: { theme: ThemePreference }): null {
  const { setTheme } = useTheme()
  const lastSyncedTheme = React.useRef<ThemePreference | null>(null)

  React.useEffect(() => {
    if (lastSyncedTheme.current === theme) return
    lastSyncedTheme.current = theme
    setTheme(theme)
  }, [setTheme, theme])

  return null
}
