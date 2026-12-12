"use client"

import dynamic from "next/dynamic"

export const TeamAccessView = dynamic(
  () => import("./team-access").then((module) => module.TeamAccessView),
  { loading: () => null }
)
