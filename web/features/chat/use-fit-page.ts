import { useEffect, useEffectEvent, useState } from "react"
import { viewport } from "./browser-viewport"
import type { useBrowser } from "./use-browser"

/**
 * Gives a page under control the size of the panel it shows in, and says once it has that size.
 * Until then the whole page is shown. Watching never reflows the agent's page.
 */
export function useFitPage(
  { tab, held, ready, controlling, action }: ReturnType<typeof useBrowser>,
  panel: HTMLDivElement | null,
  compact: boolean
) {
  const [filledTab, setFilledTab] = useState<string>()
  if (filledTab && !controlling) setFilledTab(undefined)
  const fitPage = useEffectEvent((width: number, height: number, densityChanged: boolean) => {
    const size = viewport(width, height)
    const fits = size.viewerWidth === tab?.width && size.viewerHeight === tab.height
    if (fits) setFilledTab(tab.id)
    if (fits && !densityChanged) return
    void action({ operation: "takeControl", ...size }).then(
      (result) => result && setFilledTab(tab?.id)
    )
  })
  const fitTab = held && ready && !tab?.dialog ? tab?.id : undefined
  useEffect(() => {
    if (!fitTab || !panel) return
    let lastWidth = 0
    let lastResize = 0
    let timer: ReturnType<typeof setTimeout>
    const resolution = () => matchMedia(`(resolution: ${window.devicePixelRatio}dppx)`)
    let density = resolution()
    const resize = () => {
      const { clientWidth: width, clientHeight: height } = panel
      // A phone keyboard changes the height. Keep the focused input in place.
      if (!width || !height || (compact && width === lastWidth && density.matches)) return
      clearTimeout(timer)
      const fit = () => {
        fitPage(width, height, !density.matches)
        if (!density.matches) {
          density.removeEventListener("change", resize)
          density = resolution()
          density.addEventListener("change", resize)
        }
      }
      // Toggling a layout applies at once. Dragging an edge waits for a pause.
      const dragging = performance.now() - lastResize < 250
      lastResize = performance.now()
      if (dragging) timer = setTimeout(fit, 100)
      else fit()
      lastWidth = width
    }
    const observer = new ResizeObserver(resize)
    observer.observe(panel)
    // Moving between displays can change the pixel density without resizing the panel.
    density.addEventListener("change", resize)
    return () => {
      density.removeEventListener("change", resize)
      clearTimeout(timer)
      observer.disconnect()
    }
  }, [compact, fitTab, panel])

  return held && !compact && filledTab === tab?.id
}
