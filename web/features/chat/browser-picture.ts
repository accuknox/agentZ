import { pageScale } from "./browser-viewport"

export type PageSize = { width: number; height: number }

/** Draws the live page into a canvas, and keeps each picture as sharp as the screen allows. */
export class BrowserPicture {
  /** Whether a picture is on screen. */
  showing = false
  /** The page size the picture on screen was taken at. */
  page?: PageSize
  private reported?: PageSize
  private filled = false
  private readonly resized: ResizeObserver
  private readonly restyled: MutationObserver

  constructor(
    private readonly canvas: HTMLCanvasElement,
    private readonly renderer: ImageBitmapRenderingContext
  ) {
    this.resized = new ResizeObserver(() => {
      this.place()
      this.alignPixels()
    })
    this.resized.observe(canvas)
    if (canvas.parentElement) this.resized.observe(canvas.parentElement)
    this.restyled = new MutationObserver(() => this.place())
    this.restyled.observe(canvas, { attributeFilter: ["data-filling"] })
  }

  /** The size the page has now. Its picture arrives separately. */
  report(page: PageSize) {
    this.reported = page
    this.place()
  }

  draw(image: ImageBitmap) {
    const { canvas } = this
    if (canvas.width !== image.width || canvas.height !== image.height) {
      canvas.width = image.width
      canvas.height = image.height
      this.place()
      this.alignPixels()
    }
    this.renderer.transferFromImageBitmap(image)
    this.showing = true
  }

  clear() {
    this.renderer.transferFromImageBitmap(null)
    this.showing = false
  }

  close() {
    this.resized.disconnect()
    this.restyled.disconnect()
  }

  private place() {
    const { canvas, reported } = this
    if (!reported) return
    const { width, height } = reported
    // The picture and the size it was taken at arrive separately. Pair them by shape.
    if (Math.abs(width / height - canvas.width / canvas.height) > 0.01) return
    this.page = reported
    const view = canvas.parentElement
    if (!view?.clientWidth) return
    const scale = pageScale(view.clientWidth, view.clientHeight)
    const fits =
      Math.abs(width / scale - view.clientWidth) < 2 &&
      Math.abs(height / scale - view.clientHeight) < 2
    // Once a page has filled the view, its last picture keeps its scale through a resize. A page
    // that is still the agent's size is shown whole instead.
    this.filled = canvas.hasAttribute("data-filling") && (this.filled || fits)
    canvas.style.setProperty("--page-width", this.filled ? `${width / scale}px` : null)
    canvas.style.setProperty("--page-height", this.filled ? `${height / scale}px` : null)
  }

  // Fractional display scaling can blend adjacent pixels even on a 1:1
  // stream. Only interpolate when the picture actually needs resampling.
  private alignPixels() {
    const { canvas } = this
    const { width, height } = canvas.getBoundingClientRect()
    const ratio = window.devicePixelRatio
    const native =
      Math.abs(width * ratio - canvas.width) < 1 && Math.abs(height * ratio - canvas.height) < 1
    canvas.style.imageRendering = native ? "pixelated" : ""
  }
}
