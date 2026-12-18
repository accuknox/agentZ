"use client"

import * as React from "react"
import {
  Chart as CanvasChart,
  LinearScale,
  PointElement,
  ScatterController,
  Tooltip as CanvasTooltip,
  type ChartConfiguration,
  type ChartDataset,
} from "chart.js"
import { chartTooltipStyle, chartColorProperty } from "@/components/ui/chart"
import type {
  DashboardScatterAxis,
  DashboardScatterAxes,
  DashboardScatterPoint,
  DashboardWidget,
  DashboardWidgetQueryResult,
} from "@/lib/gateway/client"

CanvasChart.register(ScatterController, PointElement, LinearScale, CanvasTooltip)

export default function DashboardScatterChart({
  axes,
  resizeDebounce,
  result,
  widget,
}: {
  axes: DashboardScatterAxes
  resizeDebounce: number
  result: DashboardWidgetQueryResult
  widget: DashboardWidget
}) {
  const canvasRef = React.useRef<HTMLCanvasElement>(null)
  const containerRef = React.useRef<HTMLDivElement>(null)
  const tooltipRef = React.useRef<HTMLDivElement>(null)

  const titleRef = React.useRef<HTMLDivElement>(null)
  const xRef = React.useRef<HTMLSpanElement>(null)
  const yRef = React.useRef<HTMLSpanElement>(null)

  React.useEffect(() => {
    const canvas = canvasRef.current
    const container = containerRef.current
    const tooltipElement = tooltipRef.current
    const title = titleRef.current
    const xValue = xRef.current
    const yValue = yRef.current
    if (!canvas || !container || !tooltipElement || !title || !xValue || !yValue) return

    const style = getComputedStyle(canvas)
    const axis = ({ label, unit }: DashboardScatterAxis) => ({
      border: { display: false },
      ticks: {
        color: style.getPropertyValue("--muted-foreground"),
        maxTicksLimit: 6,
        font: { size: 11 },
      },
      grid: { color: style.getPropertyValue("--border") },
      title: {
        display: true,
        text: unit ? `${label} (${unit})` : label,
        color: style.getPropertyValue("--muted-foreground"),
        padding: 2,
      },
    })
    const format = new Intl.NumberFormat("en-US", { maximumSignificantDigits: 8 })
    const datasets: ChartDataset<"scatter", DashboardScatterPoint[]>[] = widget.series.map(
      (series, index) => ({
        backgroundColor: style.getPropertyValue(chartColorProperty(index)),
        data: result.scatter.filter((point) => point.series === index),
        label: series.label,
        pointHoverRadius: 4,
        pointRadius: 3,
      })
    )
    const config: ChartConfiguration<"scatter", DashboardScatterPoint[]> = {
      type: "scatter",
      data: { datasets },
      options: {
        animation: false,
        maintainAspectRatio: false,
        parsing: false,
        // Chart.js still renders every observer tick when resizeDelay is set.
        responsive: false,
        plugins: {
          tooltip: {
            enabled: false,
            external: ({ tooltip, chart }) => {
              const item = tooltip.opacity === 0 ? undefined : tooltip.dataPoints[0]
              const point = item && datasets[item.datasetIndex]?.data[item.dataIndex]
              if (!point) {
                tooltipElement.hidden = true
                return
              }

              title.textContent = [item.dataset.label, point.label].filter(Boolean).join(" · ")
              xValue.textContent = format.format(point.x)
              yValue.textContent = format.format(point.y)
              tooltipElement.hidden = false
              tooltipElement.style.left = `${tooltip.caretX}px`
              tooltipElement.style.top = `${tooltip.caretY}px`
              const x = (-100 * tooltip.caretX) / chart.width
              const y = tooltip.caretY < chart.height / 2 ? "10px" : "calc(-100% - 10px)"
              tooltipElement.style.transform = `translate(${x}%, ${y})`
            },
          },
        },
        scales: { x: axis(axes.x), y: axis(axes.y) },
      },
    }
    const chart = new CanvasChart(canvas, config)
    let height = chart.height
    let nearViewport = false
    let resizePending = false
    let resizeTimer: ReturnType<typeof setTimeout> | undefined
    let themePending = false
    let themeTimer: ReturnType<typeof setTimeout> | undefined
    let width = chart.width
    const scheduleThemeUpdate = () => {
      clearTimeout(themeTimer)
      // Mutation observers share a microtask, so render each chart in its own task.
      themeTimer = setTimeout(() => {
        if (!nearViewport || !themePending) return
        chart.update("none")
        themePending = false
      })
    }
    const scheduleResize = () => {
      clearTimeout(resizeTimer)
      if (!nearViewport || !resizePending) return
      resizeTimer = setTimeout(() => {
        if (!nearViewport || !resizePending) return
        chart.resize(width, height)
        resizePending = false
      }, resizeDebounce)
    }
    const resizeObserver = new ResizeObserver((entries) => {
      for (const entry of entries) {
        if (entry.contentRect.width === 0 || entry.contentRect.height === 0) continue
        if (entry.contentRect.width === width && entry.contentRect.height === height) continue
        width = entry.contentRect.width
        height = entry.contentRect.height
        resizePending = true
      }
      scheduleResize()
    })
    const handleWindowResize = () => {
      if (chart.currentDevicePixelRatio === window.devicePixelRatio) return
      resizePending = true
      scheduleResize()
    }
    const intersectionObserver = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) nearViewport = entry.isIntersecting
        if (!nearViewport) {
          clearTimeout(resizeTimer)
          return
        }

        clearTimeout(resizeTimer)
        if (resizePending) {
          clearTimeout(themeTimer)
          chart.resize(width, height)
          resizePending = false
          themePending = false
          return
        }
        if (!themePending) return

        scheduleThemeUpdate()
      },
      { rootMargin: `${container.clientHeight}px 0px` }
    )
    const themeObserver = new MutationObserver(() => {
      chart.options.scales = { x: axis(axes.x), y: axis(axes.y) }
      for (const [index, dataset] of chart.data.datasets.entries()) {
        dataset.backgroundColor = style.getPropertyValue(chartColorProperty(index))
      }
      themePending = true
      if (!nearViewport) return

      scheduleThemeUpdate()
    })
    intersectionObserver.observe(container)
    resizeObserver.observe(container)
    themeObserver.observe(document.documentElement, {
      attributeFilter: ["class"],
      attributes: true,
    })
    window.addEventListener("resize", handleWindowResize)
    return () => {
      clearTimeout(resizeTimer)
      clearTimeout(themeTimer)
      intersectionObserver.disconnect()
      resizeObserver.disconnect()
      themeObserver.disconnect()
      window.removeEventListener("resize", handleWindowResize)
      chart.destroy()
      tooltipElement.hidden = true
    }
  }, [axes, resizeDebounce, result.scatter, widget])

  return (
    <div className="relative h-full w-full" ref={containerRef}>
      <canvas
        aria-label={`${widget.title} scatter plot`}
        className="size-full!"
        ref={canvasRef}
        role="img"
      />
      <div
        aria-hidden="true"
        className="pointer-events-none absolute z-10 w-max max-w-full border text-xs tabular-nums"
        data-slot="dashboard-scatter-tooltip"
        hidden
        ref={tooltipRef}
        style={chartTooltipStyle}
      >
        <div ref={titleRef} className="mb-1 truncate font-medium" />
        <div className="grid grid-cols-[minmax(0,1fr)_auto] gap-x-3 gap-y-1">
          <span className="truncate text-muted-foreground">{axes.x.label}</span>
          <span className="text-right">
            <span ref={xRef} />
            {axes.x.unit}
          </span>
          <span className="truncate text-muted-foreground">{axes.y.label}</span>
          <span className="text-right">
            <span ref={yRef} />
            {axes.y.unit}
          </span>
        </div>
      </div>
    </div>
  )
}
