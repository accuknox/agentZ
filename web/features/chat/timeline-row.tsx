import { getImageProps } from "next/image"
import { ChatMessage } from "@/components/ai-elements/message"
import { Shimmer } from "@/components/ai-elements/shimmer"
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import { DisabledReason, Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { useChatContext } from "./chat-context"
import { useFileWorkspace } from "./file-workspace-store"
import { type TimelineRow } from "@/features/transcript/timeline"
import { TranscriptRow } from "@/features/transcript/transcript"
import { PaperclipIcon, Undo2Icon } from "lucide-react"
import { useCallback, useId } from "react"
import { type PendingTimelineRow, type MessageActorProfile } from "./use-timeline-rows"

const workingPhrases = [
  "Turning the tiny gears",
  "Following a little spark",
  "Untangling a curious little knot",
  "Fitting the pieces into place",
  "Giving the idea a little wiggle",
  "Connecting a few dots",
  "Chasing a curious thought",
  "Winding up the thinking cap",
  "Sorting through the puzzle pieces",
  "Taking a peek under the hood",
  "Putting a thought on the workbench",
  "Tracing a promising thread",
  "Giving the gears a gentle nudge",
  "Dusting off a useful idea",
  "Finding the thread to pull",
  "Lining up the little dominoes",
  "Sketching a path through",
  "Checking the hidden corners",
  "Gathering a handful of clues",
  "Making room for an aha",
  "Stirring the thought pot",
  "Trying a different puzzle piece",
  "Following the breadcrumbs",
  "Warming up the idea engine",
  "Taking the scenic route through logic",
  "Nudging a thought into focus",
  "Tinkering with the possibilities",
  "Measuring twice, thinking once",
  "Rolling the idea around",
  "Looking for the missing piece",
  "Tugging gently at the loose ends",
  "Giving a hunch a closer look",
  "Turning the puzzle sideways",
  "Rounding up a few thoughts",
  "Finding a foothold in the details",
  "Letting an idea stretch its legs",
  "Peeking behind the question",
  "Putting the clues in order",
  "Testing the stepping stones",
  "Smoothing out a wrinkle",
  "Threading the little needle",
  "Assembling a tiny aha machine",
  "Tapping on a promising idea",
  "Finding where the pieces click",
  "Giving the details a second glance",
  "Coaxing a thought into shape",
  "Checking which way the clues point",
  "Taking a pencil to the puzzle",
  "Shaking the idea tree",
  "Getting the little ducks in a row",
] as const

export function WorkingShimmer({ text }: { text?: string }) {
  const id = useId()
  let index = 0
  for (const char of id) index = (index * 31 + char.charCodeAt(0)) % workingPhrases.length
  const fallback = workingPhrases[index] ?? workingPhrases[0]

  return <Shimmer className="min-w-0 truncate text-sm">{text ?? fallback}</Shimmer>
}

function UserMessageAvatar({
  image,
  name,
  label,
}: {
  image?: string | null
  name: string
  label: string
}) {
  const displayName = name.trim() || "User"
  const initials = displayName
    .split(/\s+/)
    .slice(0, 2)
    .map((part) => part[0]?.toUpperCase() ?? "")
    .join("")
  const avatarImage = image
    ? getImageProps({ alt: displayName, height: 32, src: image, width: 32 }).props
    : undefined

  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span aria-label={label} className="shrink-0">
          <Avatar>
            {avatarImage ? <AvatarImage {...avatarImage} /> : null}
            <AvatarFallback>{initials || "U"}</AvatarFallback>
          </Avatar>
        </span>
      </TooltipTrigger>
      <TooltipContent>{label}</TooltipContent>
    </Tooltip>
  )
}

export function TimelineRowView({
  workActive,
  agentName,
  actorProfiles,
  asleep,
  onRevert,
  revertDisabled,
  row,
  workspaceId,
}: {
  workActive: boolean
  agentName: string
  actorProfiles: Map<string, MessageActorProfile>
  asleep: boolean
  onRevert: (messageID: string) => void
  revertDisabled: boolean
  row: TimelineRow | PendingTimelineRow
  workspaceId: string
}) {
  const { previewFile } = useFileWorkspace()
  const { sessionId } = useChatContext()
  const agent = {
    name: agentName,
    workspaceId,
    openFile: useCallback(
      (path: string, name: string) => previewFile(agentName, { name, path }),
      [agentName, previewFile]
    ),
    chat: sessionId,
  }
  if (row.type !== "pending" && row.type !== "user")
    return (
      <TranscriptRow
        row={row}
        scope={`${workspaceId}:${agentName}`}
        active={workActive}
        agent={agent}
      />
    )

  const actor = row.type === "pending" ? row.author : row.actor
  const user = row.type === "pending" || row.actor?.type === "user"
  const profile = user && actor ? actorProfiles.get(actor.id) : undefined
  const name = profile?.name ?? actor?.name
  let kind = "System"
  if (row.type === "user" && row.actor?.type === "api_key") kind = "API key"
  if (user) kind = "User"
  const label = actor ? `${name} · ${kind}` : undefined
  let image = row.type === "pending" ? row.author?.image : undefined
  if (profile) image = profile.image
  const avatar =
    name && label ? <UserMessageAvatar image={image} label={label} name={name} /> : null

  if (row.type === "user")
    return (
      <TranscriptRow
        row={row}
        scope={`${workspaceId}:${agentName}`}
        agent={agent}
        avatar={avatar}
        actions={
          <DisabledReason reason={asleep ? `Revert when ${agentName} is awake` : undefined}>
            <Button
              aria-label="Revert to here"
              className="size-6"
              disabled={revertDisabled || asleep}
              onClick={() => onRevert(row.messageID)}
              size="icon"
              variant="ghost"
            >
              <Undo2Icon />
            </Button>
          </DisabledReason>
        }
      />
    )

  const status = row.progress || (asleep ? `Sends when ${agentName} is awake` : undefined)
  return (
    <ChatMessage
      from="user"
      aria-label="Pending message"
      avatar={avatar}
      footer={
        <div className="flex h-6 w-full max-w-[80%] items-center justify-end pe-11 text-xs text-muted-foreground">
          {status ? <span role="status">{status}</span> : null}
        </div>
      }
    >
      {row.files.map((file, index) => (
        <div key={index} className="flex items-center gap-1.5 text-xs text-muted-foreground">
          <PaperclipIcon className="size-3.5" />
          {file.filename}
        </div>
      ))}
      {row.text.length > 0 ? (
        <p className="text-base leading-relaxed wrap-break-word whitespace-pre-wrap text-foreground/80">
          {row.text}
        </p>
      ) : null}
    </ChatMessage>
  )
}
