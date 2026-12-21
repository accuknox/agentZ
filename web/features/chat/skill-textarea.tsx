import type { PermissionRuleset } from "@opencode/client"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { CornerDownLeft } from "lucide-react"
import {
  type ComponentProps,
  type ReactNode,
  useCallback,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react"
import {
  PromptInputTextarea,
  usePromptInputAttachments,
} from "@/components/ai-elements/prompt-input"
import { Popover, PopoverAnchor, PopoverContent } from "@/components/ui/popover"
import type { ResourceReference } from "@/lib/gateway/client"
import { createAgentOpencodeClient } from "@/lib/opencode/client"
import { useChatContext } from "./chat-context"
import styles from "./composer.module.css"

export type SkillSource = {
  attached?: ResourceReference[]
  live: boolean
  directory?: string
  permissions?: PermissionRuleset
}

function skillAtCaret(input: HTMLTextAreaElement) {
  const end = input.selectionStart
  if (end !== input.selectionEnd) return null
  // Only inspect the current skill name, even in a long pasted draft.
  const before = input.value.slice(Math.max(0, end - 66), end)
  const match = /(?:^|[\s([{,:;，。！？：、])\$([\w-]{0,64})$/.exec(before)
  const query = match?.[1]
  if (query === undefined || /^\d+$/.test(query)) return null
  return { start: end - query.length - 1, end, query: query.toLowerCase(), index: 0 }
}

function skillMarks(text: string, ids: string[]) {
  const ranges = []
  for (const id of ids) {
    const token = "$" + id
    for (
      let start = text.indexOf(token);
      start >= 0;
      start = text.indexOf(token, start + token.length)
    ) {
      const end = start + token.length
      if (!/[\w$-]/.test(text.charAt(start - 1)) && !/[\w-]/.test(text.charAt(end)))
        ranges.push({ start, end, id })
    }
  }
  ranges.sort((a, b) => a.start - b.start || b.end - a.end)
  const kept = new Set<string>()
  const marks: ReactNode[] = []
  let offset = 0
  for (const { start, end, id } of ranges) {
    if (start < offset) continue
    kept.add(id)
    marks.push(
      text.slice(offset, start),
      <mark
        key={start}
        data-pad-start={!/\S/.test(text.charAt(start - 1)) || undefined}
        data-pad-end={!/\S/.test(text.charAt(end)) || undefined}
      >
        {text.slice(start, end)}
      </mark>
    )
    offset = end
  }
  if (!kept.size) return
  marks.push(text.slice(offset), "\u200b")
  return { ids: kept.size === ids.length ? ids : ids.filter((id) => kept.has(id)), marks }
}

export function SkillTextarea({
  skills: { attached, live, directory, permissions },
  onInput,
  onKeyDown,
  ...props
}: ComponentProps<typeof PromptInputTextarea> & { skills: SkillSource }) {
  const { agentName, workspaceId } = useChatContext()
  const { skills: skillsRef } = usePromptInputAttachments()
  const [marks, setMarks] = useState<ReactNode[]>()
  const mirror = useRef<HTMLDivElement>(null)
  const skillHistory = useRef(new Set<string>())
  const syncSkills = useCallback(
    (field: HTMLTextAreaElement) => {
      for (const id of skillsRef.current ?? []) skillHistory.current.add(id)
      const highlighted = skillsRef.current && skillMarks(field.value, skillsRef.current)
      skillsRef.current = highlighted?.ids
      setMarks(highlighted?.marks)
    },
    [skillsRef]
  )
  const input = useRef<HTMLTextAreaElement>(null)
  const attach = useCallback(
    (field: HTMLTextAreaElement | null) => {
      input.current = field
      if (field && skillsRef.current) syncSkills(field)
    },
    [skillsRef, syncSkills]
  )
  const list = useRef<HTMLDivElement>(null)
  const id = useId()
  const [trigger, setTrigger] = useState<ReturnType<typeof skillAtCaret>>(null)
  const active = !!trigger && !props.disabled
  const { data, isFetching } = useQuery(
    queryOptions({
      queryKey: ["opencode", "skills", workspaceId, agentName, directory],
      enabled: live && active,
      retry: false,
      staleTime: 30_000,
      queryFn: async () => {
        const client = await createAgentOpencodeClient(agentName, workspaceId, directory)
        const result = await client.skill.list()
        return result.data.map(({ id, name, description }) => ({ id, name, description }))
      },
    })
  )

  const query = trigger?.query
  const catalog = useMemo(() => {
    if (!active) return []
    const names = new Map<string, { id: string; name: string; description?: string }>()
    for (const { name, scope } of attached ?? [])
      names.set(name, { id: name, name, description: scope })
    for (const skill of data ?? []) names.set(skill.id, skill)
    for (const rule of permissions ?? []) {
      if (rule.action === "skill" && rule.effect === "deny") names.delete(rule.resource)
    }
    return Array.from(names.values())
  }, [active, attached, data, permissions])
  const matches = useMemo(() => {
    if (!query) return catalog
    const prefix = []
    const other = []
    for (const item of catalog) {
      const name = item.name.toLowerCase()
      const key = item.id.toLowerCase()
      if (key === query || name === query) prefix.unshift(item)
      else if (name.startsWith(query) || key.startsWith(query)) prefix.push(item)
      else if (name.includes(query) || key.includes(query)) other.push(item)
    }
    return prefix.concat(other)
  }, [catalog, query])
  const index = Math.min(trigger?.index ?? 0, matches.length - 1)
  const selected = matches[index]
  const open = active && (!!selected || isFetching)

  useLayoutEffect(() => {
    list.current?.children[index]?.scrollIntoView({ block: "nearest" })
  }, [index, query])

  const highlighted = Boolean(marks)
  useLayoutEffect(() => {
    if (mirror.current && input.current) mirror.current.scrollTop = input.current.scrollTop
  }, [highlighted])

  function complete(skillID: string) {
    const field = input.current
    if (
      !field ||
      !trigger ||
      field.selectionStart !== trigger.end ||
      field.selectionEnd !== trigger.end
    )
      return
    const next = field.value[trigger.end]
    const end = next === " " ? trigger.end + 1 : trigger.end
    const space = next && /[\n\t.,!?;:)\]}，。！？：、]/.test(next) ? "" : " "
    const replacement = `$${skillID}${space}`
    if (!skillsRef.current?.includes(skillID))
      skillsRef.current = [...(skillsRef.current ?? []), skillID]
    field.setSelectionRange(trigger.start, end)
    // Native insertion keeps the replacement in the textarea's undo history.
    if (!document.execCommand?.("insertText", false, replacement)) {
      field.setRangeText(replacement, trigger.start, end, "end")
      field.dispatchEvent(new Event("input", { bubbles: true }))
    }
    setTrigger(null)
  }

  return (
    <>
      {marks && (
        <div ref={mirror} aria-hidden="true" className={styles.skillMarks}>
          {marks}
        </div>
      )}
      <PromptInputTextarea
        {...props}
        ref={attach}
        spellCheck={marks ? false : undefined}
        onScroll={({ currentTarget }) => {
          if (mirror.current) mirror.current.scrollTop = currentTarget.scrollTop
        }}
        aria-autocomplete="list"
        aria-controls={open ? id : undefined}
        aria-activedescendant={open && selected ? `${id}-${index}` : undefined}
        onBlur={() => setTrigger(null)}
        onSelect={({ currentTarget }) => {
          if (
            trigger &&
            (currentTarget.selectionStart !== trigger.end ||
              currentTarget.selectionEnd !== trigger.end)
          )
            setTrigger(null)
        }}
        onInput={(event) => {
          onInput?.(event)
          const native = event.nativeEvent
          const history =
            native instanceof InputEvent &&
            (native.inputType === "historyUndo" || native.inputType === "historyRedo")
          if (!native.isTrusted) skillHistory.current.clear()
          if (history && skillHistory.current.size) skillsRef.current = [...skillHistory.current]
          if (skillsRef.current || marks) syncSkills(event.currentTarget)
          const next =
            !history && native.isTrusted && !(native instanceof InputEvent && native.isComposing)
              ? skillAtCaret(event.currentTarget)
              : null
          if (next || trigger) setTrigger(next)
        }}
        onKeyDown={(event) => {
          const { key, nativeEvent } = event
          if (nativeEvent.isComposing || nativeEvent.keyCode === 229) return
          if (open && !event.altKey && !event.metaKey && !event.ctrlKey && !event.shiftKey) {
            if (key === "Escape") {
              event.preventDefault()
              setTrigger(null)
              return
            }
            if (selected && (key === "ArrowDown" || key === "ArrowUp")) {
              event.preventDefault()
              const step = key === "ArrowDown" ? 1 : -1
              setTrigger({ ...trigger, index: (index + step + matches.length) % matches.length })
              return
            }
            if (key === "Enter" || (selected && key === "Tab")) {
              event.preventDefault()
              if (selected && !event.repeat) complete(selected.id)
              return
            }
          }
          if (trigger && key === "Enter") setTrigger(null)
          onKeyDown?.(event)
        }}
      />
      {open && (
        <Popover open>
          <PopoverAnchor virtualRef={input} />
          <PopoverContent
            ref={list}
            id={id}
            role="listbox"
            aria-label="Skills"
            side="top"
            align="start"
            sideOffset={10}
            collisionPadding={12}
            className="max-h-[min(16.75rem,var(--radix-popover-content-available-height))] w-96 max-w-[calc(100vw-1.5rem)] gap-0 overflow-y-auto overscroll-contain p-1"
            onOpenAutoFocus={(event) => event.preventDefault()}
            onCloseAutoFocus={(event) => event.preventDefault()}
            onMouseDown={(event) => event.preventDefault()}
          >
            {!selected && <div className="px-2 py-1.5 text-muted-foreground">Loading skills…</div>}
            {matches.map(({ id: skillID, name, description }, i) => (
              <div
                key={skillID}
                id={`${id}-${i}`}
                role="option"
                aria-selected={i === index}
                className="flex cursor-pointer items-center gap-2.5 rounded-md px-2.5 py-2 [contain-intrinsic-block-size:auto_3.25rem] [content-visibility:auto] hover:bg-accent/60 aria-selected:bg-accent"
                onClick={() => complete(skillID)}
              >
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-medium">{name}</span>
                  {description && (
                    <span className="block truncate text-xs text-muted-foreground">
                      {description}
                    </span>
                  )}
                </span>
                {i === index && (
                  <CornerDownLeft className="size-3.5 shrink-0 text-muted-foreground" />
                )}
              </div>
            ))}
          </PopoverContent>
        </Popover>
      )}
    </>
  )
}
