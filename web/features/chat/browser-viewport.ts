// Chromium never makes a window narrower than this. A narrower page would sit
// beside an empty band, and the stream would squeeze both into its frame.
const minPageWidth = 500
// The page sizes the worker accepts.
const maxPage = { width: 2560, height: 1600 }
const clamp = (size: number, max: number) => Math.round(Math.min(max, Math.max(240, size)))

/** CSS pixels of the page for each CSS pixel of a view it fills. */
export const pageScale = (width: number, height: number) =>
  Math.min(Math.max(1, minPageWidth / width), maxPage.width / width, maxPage.height / height)

export function viewport(width: number, height: number) {
  const scale = pageScale(width, height)
  return {
    viewerWidth: clamp(width * scale, maxPage.width),
    viewerHeight: clamp(height * scale, maxPage.height),
    viewerScale: Math.max(1, Math.min(2, window.devicePixelRatio / scale)),
  }
}
