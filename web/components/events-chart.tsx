"use client"

import dynamic from "next/dynamic"
import { EventsChartSkeleton } from "@/components/events-chart-skeleton"

export const EventsChart = dynamic(
  () => import("@/components/events-chart-bars").then((module) => module.EventsChart),
  { loading: () => <EventsChartSkeleton />, ssr: false }
)
