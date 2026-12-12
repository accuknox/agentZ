"use client"
import dynamic from "next/dynamic"
import { NavSessionsSkeleton } from "./session-skeleton"
export const NavSessions = dynamic(
  () => import("./sessions").then((module) => module.NavSessions),
  { loading: () => <NavSessionsSkeleton groupBy="date" coding={false} /> }
)
