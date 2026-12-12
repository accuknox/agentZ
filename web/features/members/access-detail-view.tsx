"use client"

import dynamic from "next/dynamic"

export const AccessDetailView = dynamic(
  () => import("./access-graph").then((module) => module.AccessDetailView),
  { loading: () => null }
)
