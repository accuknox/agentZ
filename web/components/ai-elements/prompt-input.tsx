"use client"

import { Button } from "@/components/ui/button"
import { InputGroupButton, InputGroupTextarea } from "@/components/ui/input-group"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"
import { useIsMobile } from "@/hooks/use-media-query"
import { nanoid } from "nanoid"
import { v4 as uuidv4 } from "uuid"
import type { ChatInputRequest } from "@/lib/gateway/client"
import { ArrowUpIcon, CheckIcon, CornerUpRightIcon, ListPlusIcon, SquareIcon } from "lucide-react"
import type {
  ChangeEventHandler,
  ClipboardEventHandler,
  ComponentProps,
  FormEvent,
  FormEventHandler,
  HTMLAttributes,
  KeyboardEventHandler,
  ReactNode,
  RefObject,
} from "react"
import {
  Children,
  createContext,
  useCallback,
  useContext,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react"

type PromptInputFileBase = {
  filename: string
  mediaType: string
  size: number
  type: "file"
}

export type PromptInputFile =
  | (PromptInputFileBase & { file: File; source: "local"; url: string })
  | (PromptInputFileBase & { path: string; source: "workspace"; url?: string })

type PromptInputItem = PromptInputFile & { id: string }

interface AttachmentsContext {
  files: PromptInputItem[]
  add: (files: File[] | FileList) => void
  remove: (id: string) => void
  openFileDialog: () => void
}

const PromptInputLayoutContext = createContext(false)

const LocalAttachmentsContext = createContext<AttachmentsContext | null>(null)

function revokeLocalFiles(files: readonly PromptInputItem[]) {
  for (const file of files) {
    if (file.source === "local") URL.revokeObjectURL(file.url)
  }
}

export const usePromptInputAttachments = () => {
  const context = useContext(LocalAttachmentsContext)
  if (!context) {
    throw new Error("usePromptInputAttachments must be used within a PromptInput")
  }
  return context
}

export interface PromptInputMessage {
  requestID?: string
  text: string
  files: PromptInputFile[]
}

// Imperative handle for seeding the uncontrolled composer from outside, e.g.
// refilling a reverted turn's text and attachments to edit and resend.
export type PromptInputController = {
  setMessage: (message: PromptInputMessage) => void
  getMessage: () => PromptInputMessage
}

type PromptInputProps = Omit<HTMLAttributes<HTMLFormElement>, "onSubmit" | "onError"> & {
  disabled?: boolean
  submitDisabled?: boolean
  clearOnSubmit?: boolean
  multiple?: boolean
  globalDrop?: boolean
  maxFiles?: number
  maxFileSize?: number
  mobile?: boolean
  initialMessage?: PromptInputMessage
  onMessageChange?: (message: PromptInputMessage) => void
  controllerRef?: RefObject<PromptInputController | null>
  onError?: (code: "max_files" | "max_file_size") => void
  delivery?: ChatInputRequest["delivery"]
  alternateDelivery?: ChatInputRequest["delivery"]
  onSubmit: (
    message: PromptInputMessage,
    event: FormEvent<HTMLFormElement>,
    delivery: ChatInputRequest["delivery"]
  ) => void | Promise<void>
  onSubmitError: (message: PromptInputMessage) => void
}

export const PromptInput = ({
  className,
  disabled = false,
  submitDisabled = false,
  clearOnSubmit = true,
  multiple,
  globalDrop,
  maxFiles,
  maxFileSize,
  mobile = false,
  controllerRef,
  initialMessage,
  onMessageChange,
  onInput,
  onError,
  onSubmit,
  onSubmitError,
  delivery = "steer",
  alternateDelivery = delivery,
  children,
  ...props
}: PromptInputProps) => {
  const inputRef = useRef<HTMLInputElement | null>(null)
  const formRef = useRef<HTMLFormElement | null>(null)
  const requestedDelivery = useRef<ChatInputRequest["delivery"] | undefined>(undefined)
  const [hasText, setHasText] = useState(Boolean(initialMessage?.text.trim()))
  const requestID = useRef(initialMessage?.requestID ?? uuidv4())
  const [items, setItems] = useState<PromptInputItem[]>(() =>
    (initialMessage?.files ?? []).map((file) => ({
      ...file,
      id: nanoid(),
      ...(file.source === "local" ? { url: URL.createObjectURL(file.file) } : {}),
    }))
  )
  const [isDraggingFiles, setIsDraggingFiles] = useState(false)
  const filesRef = useRef(items)

  const replaceItems = useCallback((next: PromptInputItem[]) => {
    filesRef.current = next
    setItems(next)
  }, [])

  const openFileDialog = useCallback(() => {
    inputRef.current?.click()
  }, [])

  const add = useCallback(
    (fileList: File[] | FileList) => {
      if (disabled) return
      requestID.current = uuidv4()
      const incoming = [...fileList]
      const sized =
        maxFileSize !== undefined ? incoming.filter((file) => file.size <= maxFileSize) : incoming
      if (sized.length < incoming.length) {
        onError?.("max_file_size")
      }
      if (sized.length === 0) {
        return
      }

      const current = filesRef.current
      const capacity = maxFiles !== undefined ? Math.max(0, maxFiles - current.length) : undefined
      const capped = capacity !== undefined ? sized.slice(0, capacity) : sized
      if (capacity !== undefined && sized.length > capacity) {
        onError?.("max_files")
      }

      const next: PromptInputItem[] = capped.map((file) => ({
        file,
        filename: file.name,
        id: nanoid(),
        mediaType: file.type || "application/octet-stream",
        size: file.size,
        source: "local",
        type: "file",
        url: URL.createObjectURL(file),
      }))
      if (next.length > 0) replaceItems([...current, ...next])
    },
    [disabled, maxFiles, maxFileSize, onError, replaceItems]
  )

  const remove = useCallback(
    (id: string) => {
      requestID.current = uuidv4()
      const current = filesRef.current
      const found = current.find((file) => file.id === id)
      if (!found) return
      revokeLocalFiles([found])
      replaceItems(current.filter((file) => file.id !== id))
    },
    [replaceItems]
  )

  const setMessage = useCallback(
    (message: PromptInputMessage) => {
      requestID.current = message.requestID ?? uuidv4()
      const next = message.files.map((file) => ({
        ...file,
        id: nanoid(),
        ...(file.source === "local" ? { url: URL.createObjectURL(file.file) } : {}),
      }))
      // Each local file above owns a fresh URL, even when reusing a File.
      revokeLocalFiles(filesRef.current)
      replaceItems(next)

      const textarea = formRef.current?.querySelector("textarea")
      if (textarea) {
        textarea.value = message.text
        // The textarea is uncontrolled; a native input event re-runs its
        // autosize after a programmatic value change.
        textarea.dispatchEvent(new Event("input", { bubbles: true }))
        textarea.focus()
        const end = message.text.length
        textarea.setSelectionRange(end, end)
      }
    },
    [replaceItems]
  )

  const reportItems = useEffectEvent((files: PromptInputItem[]) => {
    if (!formRef.current) return
    const text = formRef.current.querySelector("textarea")?.value ?? ""
    onMessageChange?.({ requestID: requestID.current, text, files })
  })
  useEffect(() => {
    reportItems(items)
  }, [items])

  useLayoutEffect(() => {
    if (!controllerRef) return
    controllerRef.current = {
      setMessage,
      getMessage: () => ({
        requestID: requestID.current,
        text: formRef.current?.querySelector("textarea")?.value ?? "",
        files: filesRef.current,
      }),
    }
    return () => {
      controllerRef.current = null
    }
  }, [controllerRef, setMessage])

  useEffect(() => {
    const onDragOver = (e: DragEvent) => {
      if (!e.dataTransfer?.types.includes("Files")) return
      setIsDraggingFiles(!disabled)
      e.preventDefault()
    }
    const onDragEnter = (e: DragEvent) => {
      if (!disabled && e.dataTransfer?.types.includes("Files")) {
        setIsDraggingFiles(true)
      }
    }
    const onDragLeave = (e: DragEvent) => {
      if (globalDrop ? e.relatedTarget === null : e.currentTarget === e.target) {
        setIsDraggingFiles(false)
      }
    }
    const onDrop = (e: DragEvent) => {
      if (!e.dataTransfer?.types.includes("Files")) return
      e.preventDefault()
      setIsDraggingFiles(false)
      if (e.dataTransfer?.files && e.dataTransfer.files.length > 0) {
        add(e.dataTransfer.files)
      }
    }

    if (globalDrop) {
      document.addEventListener("dragenter", onDragEnter)
      document.addEventListener("dragover", onDragOver)
      document.addEventListener("dragleave", onDragLeave)
      document.addEventListener("drop", onDrop)
      return () => {
        document.removeEventListener("dragenter", onDragEnter)
        document.removeEventListener("dragover", onDragOver)
        document.removeEventListener("dragleave", onDragLeave)
        document.removeEventListener("drop", onDrop)
      }
    }

    const form = formRef.current
    if (!form) return
    form.addEventListener("dragenter", onDragEnter)
    form.addEventListener("dragover", onDragOver)
    form.addEventListener("dragleave", onDragLeave)
    form.addEventListener("drop", onDrop)
    return () => {
      form.removeEventListener("dragenter", onDragEnter)
      form.removeEventListener("dragover", onDragOver)
      form.removeEventListener("dragleave", onDragLeave)
      form.removeEventListener("drop", onDrop)
    }
  }, [add, disabled, globalDrop])

  useEffect(
    () => () => {
      revokeLocalFiles(filesRef.current)
    },
    []
  )

  const handleChange: ChangeEventHandler<HTMLInputElement> = useCallback(
    (event) => {
      if (event.currentTarget.files) {
        add(event.currentTarget.files)
      }
      event.currentTarget.value = ""
    },
    [add]
  )

  const attachmentsCtx = useMemo<AttachmentsContext>(
    () => ({
      add,
      files: items,
      openFileDialog,
      remove,
    }),
    [add, items, openFileDialog, remove]
  )
  const handleSubmit: FormEventHandler<HTMLFormElement> = useCallback(
    async (event) => {
      event.preventDefault()

      const form = event.currentTarget
      const textarea = form.querySelector("textarea")
      const text = textarea ? textarea.value : ""

      const nextDelivery = requestedDelivery.current ?? delivery
      requestedDelivery.current = undefined
      if (disabled || submitDisabled) return
      const submitted = filesRef.current
      if (!text.trim() && !submitted.length) return
      const submittedID = requestID.current
      if (clearOnSubmit) requestID.current = uuidv4()
      const message = {
        requestID: submittedID,
        text,
        files: submitted.map(({ id: _id, ...file }) => file),
      }
      if (clearOnSubmit) {
        if (textarea) {
          textarea.value = ""
          textarea.style.removeProperty("height")
        }
        setHasText(false)
        replaceItems([])
        onMessageChange?.({ requestID: requestID.current, text: "", files: [] })
      }
      try {
        await onSubmit(message, event, nextDelivery)
        if (clearOnSubmit) revokeLocalFiles(submitted)
      } catch {
        // Edits stay in place until acknowledgement. Cleared submissions need
        // recovery through their draft owner, including after navigation.
        if (clearOnSubmit) {
          onSubmitError(message)
          revokeLocalFiles(submitted)
        }
      }
    },
    [
      disabled,
      submitDisabled,
      clearOnSubmit,
      delivery,
      onMessageChange,
      onSubmit,
      onSubmitError,
      replaceItems,
    ]
  )

  return (
    <PromptInputDispatchContext
      value={{
        delivery,
        alternateDelivery,
        hasContent: hasText || items.length > 0,
        submit: (nextDelivery) => {
          requestedDelivery.current = nextDelivery
          formRef.current?.requestSubmit()
        },
      }}
    >
      <LocalAttachmentsContext.Provider value={attachmentsCtx}>
        <PromptInputLayoutContext.Provider value={mobile}>
          <input
            aria-label="Upload files"
            className="hidden"
            disabled={disabled}
            multiple={multiple}
            onChange={handleChange}
            ref={inputRef}
            title="Upload files"
            type="file"
          />
          <form
            onInput={(event) => {
              onInput?.(event)
              const text = event.currentTarget.querySelector("textarea")?.value ?? ""
              setHasText(Boolean(text.trim()))
              onMessageChange?.({
                requestID: requestID.current,
                text,
                files: filesRef.current,
              })
            }}
            onInputCapture={(event) => {
              // Restoring a draft dispatches input for autosizing, not a new send.
              if (event.isTrusted) requestID.current = uuidv4()
            }}
            className={cn("w-full", className)}
            inert={disabled}
            onSubmit={handleSubmit}
            ref={formRef}
            {...props}
          >
            <div
              className={cn(
                "relative flex w-full min-w-0 flex-col overflow-hidden rounded-[22px]",
                isDraggingFiles && "ring-2 ring-primary/30"
              )}
              data-slot="prompt-input-surface"
              role="group"
            >
              {children}
              {isDraggingFiles ? (
                <div className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center rounded-[inherit] border-2 border-dashed border-primary bg-background/90 text-sm font-medium text-primary backdrop-blur-sm">
                  Drop files to attach
                </div>
              ) : null}
            </div>
          </form>
        </PromptInputLayoutContext.Provider>
      </LocalAttachmentsContext.Provider>
    </PromptInputDispatchContext>
  )
}

export const PromptInputBody = ({ className, ...props }: HTMLAttributes<HTMLDivElement>) => {
  return (
    <div
      className={cn(
        "group/prompt-body grid min-h-10 w-full min-w-0 grid-cols-[auto_minmax(0,1fr)_auto_auto] items-center gap-x-2 gap-y-1.5",
        className
      )}
      {...props}
    />
  )
}

type PromptInputTextareaProps = ComponentProps<typeof InputGroupTextarea>

export const PromptInputTextarea = ({
  ref,
  onChange,
  onBlur,
  onInput,
  onKeyDown,
  className,
  disabled,
  placeholder = "Put your idea, question, or next task here...",
  ...props
}: PromptInputTextareaProps) => {
  const attachments = usePromptInputAttachments()
  const mobile = useContext(PromptInputLayoutContext)
  const isMobile = useIsMobile() || mobile
  const [isComposing, setIsComposing] = useState(false)
  const textareaRef = useRef<HTMLTextAreaElement | null>(null)
  const wasDisabledRef = useRef(Boolean(disabled))

  const focusTextarea = useCallback(() => {
    if (isMobile) return
    window.requestAnimationFrame(() => {
      const element = textareaRef.current
      if (!element) return
      if (document.activeElement === element) return
      // A completed reply must not take focus from a terminal or another form.
      if (
        document.activeElement !== document.body &&
        !element.form?.contains(document.activeElement)
      )
        return
      element.focus()
    })
  }, [isMobile])

  const resizeTextarea = useCallback((element?: HTMLTextAreaElement | null) => {
    const node = element ?? textareaRef.current
    if (!node || CSS.supports("field-sizing", "content")) return
    // Older browsers need an imperative fallback; sizing never changes React
    // layout state or the control row's geometry.
    node.style.setProperty("height", "auto")
    node.style.setProperty("height", `${node.scrollHeight}px`)
  }, [])

  const setTextareaRef = useCallback(
    (node: HTMLTextAreaElement | null) => {
      textareaRef.current = node

      if (typeof ref === "function") {
        ref(node)
        return
      }

      if (ref) {
        ref.current = node
      }
    },
    [ref]
  )

  const dispatch = useContext(PromptInputDispatchContext)

  const handleKeyDown: KeyboardEventHandler<HTMLTextAreaElement> = useCallback(
    (e) => {
      onKeyDown?.(e)

      if (e.defaultPrevented) {
        return
      }

      if (e.key === "Enter") {
        if (isComposing || e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) return
        if (e.repeat) {
          e.preventDefault()
          return
        }
        if (e.shiftKey || e.altKey) {
          return
        }
        e.preventDefault()

        dispatch?.submit(e.ctrlKey || e.metaKey ? dispatch.alternateDelivery : dispatch.delivery)
      }

      if (e.key === "Backspace" && e.currentTarget.value === "" && attachments.files.length > 0) {
        e.preventDefault()
        const lastAttachment = attachments.files.at(-1)
        if (lastAttachment) {
          attachments.remove(lastAttachment.id)
        }
      }
    },
    [onKeyDown, isComposing, attachments, dispatch]
  )

  const handlePaste: ClipboardEventHandler<HTMLTextAreaElement> = useCallback(
    (event) => {
      const items = event.clipboardData?.items

      if (!items) {
        return
      }

      const files: File[] = []

      for (const item of items) {
        if (item.kind === "file") {
          const file = item.getAsFile()
          if (file) {
            files.push(file)
          }
        }
      }

      if (files.length > 0) {
        attachments.add(files)
      }
    },
    [attachments]
  )

  const handleInput = useCallback<NonNullable<PromptInputTextareaProps["onInput"]>>(
    (event) => {
      resizeTextarea(event.currentTarget)
      onInput?.(event)
    },
    [onInput, resizeTextarea]
  )

  useEffect(() => {
    resizeTextarea()
  }, [resizeTextarea])

  useEffect(() => {
    focusTextarea()
  }, [focusTextarea])

  useEffect(() => {
    if (disabled) {
      wasDisabledRef.current = true
      return
    }

    if (!wasDisabledRef.current) {
      return
    }

    // Re-enable happens after the agent finishes streaming, so wait until the
    // textarea is interactive again before restoring focus for the next turn.
    wasDisabledRef.current = false
    focusTextarea()
  }, [disabled, focusTextarea])

  return (
    <InputGroupTextarea
      aria-label="Message"
      autoComplete="off"
      className={cn(
        "[field-sizing:content] max-h-48 min-h-7 px-1 py-0.5 text-base leading-6 whitespace-pre-wrap placeholder:font-normal lg:text-[15px]",
        className
      )}
      name="message"
      onBlur={onBlur}
      onChange={onChange}
      onCompositionEnd={() => setIsComposing(false)}
      onCompositionStart={() => setIsComposing(true)}
      onInput={handleInput}
      onKeyDown={handleKeyDown}
      onPaste={handlePaste}
      placeholder={placeholder}
      ref={setTextareaRef}
      rows={1}
      disabled={disabled}
      {...props}
    />
  )
}

type PromptInputButtonTooltip =
  | string
  | {
      content: ReactNode
      shortcut?: string
      side?: ComponentProps<typeof TooltipContent>["side"]
    }

type PromptInputButtonProps = ComponentProps<typeof InputGroupButton> & {
  tooltip?: PromptInputButtonTooltip
}

export const PromptInputButton = ({
  variant = "ghost",
  className,
  size,
  tooltip,
  ...props
}: PromptInputButtonProps) => {
  const newSize = size ?? (Children.count(props.children) > 1 ? "sm" : "icon-sm")

  const button = (
    <InputGroupButton
      className={cn(
        "rounded-full data-[variant=ghost]:hover:bg-foreground/6 data-[variant=ghost]:aria-expanded:bg-foreground/8 data-[variant=ghost]:data-[state=open]:bg-foreground/8 dark:data-[variant=ghost]:hover:bg-foreground/10 dark:data-[variant=ghost]:aria-expanded:bg-foreground/12 dark:data-[variant=ghost]:data-[state=open]:bg-foreground/12",
        className
      )}
      size={newSize}
      type="button"
      variant={variant}
      {...props}
    />
  )

  if (!tooltip) {
    return button
  }

  const tooltipContent = typeof tooltip === "string" ? tooltip : tooltip.content
  const shortcut = typeof tooltip === "string" ? undefined : tooltip.shortcut
  const side = typeof tooltip === "string" ? "top" : (tooltip.side ?? "top")

  return (
    <Tooltip>
      <TooltipTrigger asChild>{button}</TooltipTrigger>
      <TooltipContent side={side}>
        {tooltipContent}
        {shortcut && <span className="ml-2 text-muted-foreground">{shortcut}</span>}
      </TooltipContent>
    </Tooltip>
  )
}

const PromptInputDispatchContext = createContext<{
  delivery: ChatInputRequest["delivery"]
  alternateDelivery: ChatInputRequest["delivery"]
  hasContent: boolean
  submit: (delivery: ChatInputRequest["delivery"]) => void
} | null>(null)

// Keep content and modifier subscriptions inside the composer, away from the
// timeline and sidebar. The fixed control never changes the footer's geometry.
export function PromptInputAction({
  busy,
  stopping,
  disabled,
  canStop,
  editing,
  onStop,
}: {
  busy: boolean
  stopping: boolean
  disabled: boolean
  canStop: boolean
  editing: boolean
  onStop: () => void
}) {
  const dispatch = useContext(PromptInputDispatchContext)
  const [alternate, setAlternate] = useState(false)
  useEffect(() => {
    const update = (event: KeyboardEvent) => setAlternate(event.ctrlKey || event.metaKey)
    const reset = () => setAlternate(false)
    window.addEventListener("keydown", update)
    window.addEventListener("keyup", update)
    window.addEventListener("blur", reset)
    return () => {
      window.removeEventListener("keydown", update)
      window.removeEventListener("keyup", update)
      window.removeEventListener("blur", reset)
    }
  }, [])
  if (!dispatch) return null
  const stop = busy && !dispatch.hasContent && !editing
  const delivery = alternate ? dispatch.alternateDelivery : dispatch.delivery
  let label = "Send message"
  let icon = <ArrowUpIcon />
  if (busy) {
    label = delivery === "queue" ? "Queue message" : "Steer response"
    icon = delivery === "queue" ? <ListPlusIcon /> : <CornerUpRightIcon />
  }
  if (editing) {
    label = "Save queued message"
    icon = <CheckIcon />
  }
  if (stop) {
    label = stopping ? "Stopping" : "Stop run"
    icon = <SquareIcon className="fill-current" />
  }
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          type="button"
          variant={stop ? "destructive" : "default"}
          size="icon"
          className="size-9 shrink-0 rounded-full shadow-xs transition-colors duration-150 sm:size-8"
          aria-label={label}
          disabled={stop ? !canStop : disabled || !dispatch.hasContent}
          onPointerDown={(event) => {
            if (event.pointerType === "mouse") event.preventDefault()
          }}
          onClick={(event) => {
            if (stop) {
              // Send becomes Stop in place, so the second click of the
              // double click that sent must not stop the new message.
              if (event.detail < 2) onStop()
              return
            }
            dispatch.submit(
              event.ctrlKey || event.metaKey ? dispatch.alternateDelivery : dispatch.delivery
            )
          }}
        >
          {icon}
        </Button>
      </TooltipTrigger>
      <TooltipContent>
        {label}
        {busy && !stop && !editing && dispatch.delivery !== dispatch.alternateDelivery
          ? ` · Ctrl+Enter to ${dispatch.alternateDelivery}`
          : ""}
      </TooltipContent>
    </Tooltip>
  )
}
