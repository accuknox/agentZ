"use client"

import { EffectiveAccessSkeleton } from "@/features/members/effective-access-skeleton"
import dynamic from "next/dynamic"

export const TeamAccessView = dynamic(
  () => import("./team-access").then((module) => module.TeamAccessView),
  { loading: EffectiveAccessSkeleton }
)
