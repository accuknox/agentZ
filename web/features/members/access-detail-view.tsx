"use client"

import { EffectiveAccessSkeleton } from "@/features/members/effective-access-skeleton"
import dynamic from "next/dynamic"

export const AccessDetailView = dynamic(
  () => import("./access-graph").then((module) => module.AccessDetailView),
  { loading: EffectiveAccessSkeleton }
)
