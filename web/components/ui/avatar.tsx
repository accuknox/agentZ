"use client"

import * as React from "react"
import { Avatar as AvatarPrimitive } from "radix-ui"

import { cn } from "@/lib/utils"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

function Avatar({
  className,
  size = "default",
  ...props
}: React.ComponentProps<typeof AvatarPrimitive.Root> & {
  size?: "default" | "sm" | "lg"
}) {
  return (
    <AvatarPrimitive.Root
      data-slot="avatar"
      data-size={size}
      className={cn(
        "group/avatar relative flex size-8 shrink-0 rounded-full select-none after:absolute after:inset-0 after:rounded-full after:border after:border-border after:mix-blend-darken data-[size=lg]:size-10 data-[size=sm]:size-6 dark:after:mix-blend-lighten",
        className
      )}
      {...props}
    />
  )
}

function AvatarImage({ className, ...props }: React.ComponentProps<typeof AvatarPrimitive.Image>) {
  return (
    <AvatarPrimitive.Image
      data-slot="avatar-image"
      className={cn("aspect-square size-full rounded-full object-cover", className)}
      {...props}
    />
  )
}

function AvatarFallback({
  className,
  ...props
}: React.ComponentProps<typeof AvatarPrimitive.Fallback>) {
  return (
    <AvatarPrimitive.Fallback
      data-slot="avatar-fallback"
      className={cn(
        "flex size-full items-center justify-center rounded-full bg-muted text-sm text-muted-foreground group-data-[size=sm]/avatar:text-xs",
        className
      )}
      {...props}
    />
  )
}

/** initialsFromLabel returns up to two initials from a person's name or email. */
function initialsFromLabel(label: string) {
  return label
    .split(/\s+/)
    .slice(0, 2)
    .map((part) => part[0]?.toUpperCase())
    .join("")
}

/** UserIdentity presents a person's avatar, name, and email as one unit. */
function UserIdentity({
  className,
  email,
  image,
  name,
  secondary = true,
  size = "sm",
}: {
  className?: string
  email?: string | null
  image?: string | null
  name?: string | null
  secondary?: boolean
  size?: "default" | "sm"
}) {
  const label = name || email || "Unknown user"

  return (
    <span className={cn("flex min-w-0 items-center gap-2", className)}>
      <Avatar size={size}>
        <AvatarImage alt={label} src={image ?? undefined} />
        <AvatarFallback>{initialsFromLabel(label)}</AvatarFallback>
      </Avatar>
      <span className="min-w-0 leading-tight">
        <span className="block truncate font-medium" title={label}>
          {label}
        </span>
        {secondary && name && email ? (
          <span className="block truncate text-xs text-muted-foreground" title={email}>
            {email}
          </span>
        ) : null}
      </span>
    </span>
  )
}

/** UserAvatar renders only a person's avatar; hovering reveals their name and email. */
function UserAvatar({
  className,
  email,
  id,
  image,
  name,
  size = "sm",
}: {
  className?: string
  email?: string | null
  id?: string
  image?: string | null
  name?: string | null
  size?: "default" | "sm"
}) {
  const label = name || email || id || "Unknown user"

  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Avatar className={className} size={size}>
          <AvatarImage alt={label} src={image ?? undefined} />
          <AvatarFallback>{initialsFromLabel(label)}</AvatarFallback>
        </Avatar>
      </TooltipTrigger>
      <TooltipContent sideOffset={4}>
        <span className="max-w-64 truncate">
          {label}
          {email && email !== label ? <span className="text-background/60"> · {email}</span> : null}
        </span>
      </TooltipContent>
    </Tooltip>
  )
}

/** OrganizationAvatar renders a public organization image with an initials fallback. */
function OrganizationAvatar({
  className,
  logo,
  name,
  size = "default",
}: {
  className?: string
  logo: string | null
  name: string
  size?: "default" | "sm" | "lg"
}) {
  return (
    <Avatar className={className} size={size}>
      <AvatarImage alt={`${name} profile picture`} src={logo ?? undefined} />
      <AvatarFallback>{initialsFromLabel(name)}</AvatarFallback>
    </Avatar>
  )
}

export {
  Avatar,
  AvatarImage,
  AvatarFallback,
  initialsFromLabel,
  OrganizationAvatar,
  UserAvatar,
  UserIdentity,
}
