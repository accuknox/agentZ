"use client"

import dynamic from "next/dynamic"

export const CodingActivity = dynamic(
  () => import("./git-actions").then((module) => module.CodingActivity),
  { loading: () => null }
)
