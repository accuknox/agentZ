import { getImageProps } from "next/image"
import { Attachment, AttachmentPreview, Attachments } from "@/components/ai-elements/attachments"
import { ChatMessage } from "@/components/ai-elements/message"
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import { DisabledReason, Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { useChatContext } from "./chat-context"
import { useFileWorkspace } from "./file-workspace-store"
import { type TimelineRow } from "@/features/transcript/timeline"
import { TranscriptRow } from "@/features/transcript/transcript"
import { replaceEqualDeep } from "@tanstack/react-query"
import { Undo2Icon } from "lucide-react"
import { memo, useCallback } from "react"
import { type PendingTimelineRow, type MessageActorProfile } from "./use-timeline-rows"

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

function TimelineRowContent({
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
  const openFile = useCallback(
    (path: string, name: string) => previewFile(agentName, { name, path }),
    [agentName, previewFile]
  )
  const agent = { name: agentName, workspaceId, openFile, chat: sessionId }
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
      {row.files.length > 0 && (
        <Attachments className="gap-[6px]" variant="composer">
          {row.files.map((file, index) => (
            <Attachment
              key={index}
              data={"source" in file ? { ...file, id: String(index) } : { ...file, type: "file" }}
            >
              <AttachmentPreview />
            </Attachment>
          ))}
        </Attachments>
      )}
      {row.text.length > 0 ? (
        <p className="text-base leading-relaxed font-normal wrap-break-word whitespace-pre-wrap text-message-foreground">
          {row.text}
        </p>
      ) : null}
    </ChatMessage>
  )
}

// Every streamed event projects new row objects. Only rows whose content changed render again.
export const TimelineRowView = memo(
  TimelineRowContent,
  (previous, next) => replaceEqualDeep(previous, next) === previous
)
