"use client"

import * as React from "react"
import {
  Chart as CanvasChart,
  Legend as CanvasLegend,
  LinearScale,
  PointElement,
  ScatterController,
  Tooltip as CanvasTooltip,
  type ChartConfiguration,
  type ChartDataset,
} from "chart.js"
import { chartTooltipStyle, chartColorProperty } from "@/components/ui/chart"
import type {
  DashboardScatterAxes,
  DashboardScatterPoint,
  DashboardWidget,
  DashboardWidgetQueryResult,
} from "@/lib/gateway/client"

CanvasChart.register(ScatterController, PointElement, LinearScale, CanvasLegend, CanvasTooltip)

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

  React.useEffect(() => {
    const canvas = canvasRef.current
    const container = containerRef.current
    const tooltipElement = tooltipRef.current
    if (!canvas || !container || !tooltipElement) return

    const title = document.createElement("div")
    title.className = "mb-2 font-medium"
    const coordinates = document.createElement("div")
    coordinates.className = "grid grid-cols-[auto_1fr] gap-x-3 tabular-nums"
    const xLabel = document.createElement("span")
    xLabel.className = "text-muted-foreground"
    const xValue = document.createElement("span")
    xValue.className = "text-right"
    const yLabel = document.createElement("span")
    yLabel.className = "text-muted-foreground"
    const yValue = document.createElement("span")
    yValue.className = "text-right"
    coordinates.append(xLabel, xValue, yLabel, yValue)
    tooltipElement.replaceChildren(title, coordinates)

    const style = getComputedStyle(canvas)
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
        borderColor: style.getPropertyValue("--border"),
        color: style.getPropertyValue("--muted-foreground"),
        maintainAspectRatio: false,
        parsing: false,
        // Chart.js still renders every observer tick when resizeDelay is set.
        responsive: false,
        plugins: {
          legend: {
            labels: {
              boxHeight: 8,
              boxWidth: 8,
              padding: 12,
              usePointStyle: true,
            },
          },
          tooltip: {
            enabled: false,
            external: ({ tooltip }) => {
              if (tooltip.opacity === 0) {
                tooltipElement.hidden = true
                return
              }
              const item = tooltip.dataPoints[0]
              if (!item) {
                tooltipElement.hidden = true
                return
              }
              const point = datasets[item.datasetIndex]?.data[item.dataIndex]
              if (!point) {
                tooltipElement.hidden = true
                return
              }

              title.hidden = !point.label
              title.textContent = point.label ?? ""
              xLabel.textContent = `${axes.x.label}:`
              xValue.textContent = `${point.x}${axes.x.unit ?? ""}`
              yLabel.textContent = `${axes.y.label}:`
              yValue.textContent = `${point.y}${axes.y.unit ?? ""}`
              tooltipElement.style.left = `${tooltip.caretX}px`
              tooltipElement.style.top = `${tooltip.caretY}px`
              const translateX =
                tooltip.xAlign === "left" ? "0" : tooltip.xAlign === "right" ? "-100%" : "-50%"
              const translateY = tooltip.yAlign === "top" ? "8px" : "calc(-100% - 8px)"
              tooltipElement.style.transform = `translate(${translateX}, ${translateY})`
              tooltipElement.hidden = false
            },
          },
        },
        scales: {
          x: {
            border: { display: false },
          },
          y: {
            border: { display: false },
          },
        },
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
      const nextStyle = getComputedStyle(canvas)
      chart.options.borderColor = nextStyle.getPropertyValue("--border")
      chart.options.color = nextStyle.getPropertyValue("--muted-foreground")
      for (const [index, dataset] of chart.data.datasets.entries()) {
        dataset.backgroundColor = nextStyle.getPropertyValue(chartColorProperty(index))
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
      tooltipElement.replaceChildren()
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
        className="pointer-events-none absolute z-10 border text-xs"
        data-slot="dashboard-scatter-tooltip"
        hidden
        ref={tooltipRef}
        style={chartTooltipStyle}
      />
    </div>
  )
}
