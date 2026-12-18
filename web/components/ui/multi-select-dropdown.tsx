"use client"

import {
  Fragment,
  useId,
  useLayoutEffect,
  useState,
  type ComponentType,
  type ComponentProps,
  type ReactElement,
  type ReactNode,
  type SVGProps,
} from "react"
import { ChevronDownIcon, PlusIcon } from "lucide-react"
import { cn } from "@/lib/utils"
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { TruncatedText } from "@/components/ui/tooltip"

type MultiSelectDropdownOptionIdentity =
  | {
      icon: ComponentType<SVGProps<SVGSVGElement>>
      iconElement?: never
      image?: never
      initials?: never
    }
  | {
      icon?: never
      iconElement: ReactElement
      image?: never
      initials?: never
    }
  | {
      icon?: never
      iconElement?: never
      image: string | null
      initials: string
    }

export type MultiSelectDropdownOption = MultiSelectDropdownOptionIdentity & {
  badge?: string
  badgeIcon?: ComponentType<SVGProps<SVGSVGElement>>
  group?: string
  label: string
  selectedLabel?: ReactElement
  description?: string
  value: string
  disabled?: boolean
}

function MultiSelectDropdown({
  allowCustomValues = false,
  className,
  contentClassName,
  disabled,
  emptyMessage = "No options found.",
  footer,
  id,
  invalid = false,
  onBlurAction,
  onValueChangeAction,
  options,
  placeholder = "Select options",
  searchPlaceholder = "Search...",
  value,
  ...triggerProps
}: {
  allowCustomValues?: boolean
  className?: string
  contentClassName?: string
  disabled?: boolean
  emptyMessage?: string
  footer?: ReactNode
  id?: string
  invalid?: boolean
  onBlurAction?: () => void
  onValueChangeAction: (value: string[]) => void
  options: MultiSelectDropdownOption[]
  placeholder?: string
  searchPlaceholder?: string
  value: string[]
} & Pick<ComponentProps<"button">, "ref" | "aria-required" | "aria-describedby" | "aria-label">) {
  const listId = useId()
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState("")
  useLayoutEffect(
    () => () => {
      setOpen(false)
      setSearch("")
    },
    []
  )
  const selectedValues = new Set(value)
  const customValue = search.trim()
  const groups = new Map<string | undefined, MultiSelectDropdownOption[]>()
  for (const option of options) {
    const group = groups.get(option.group)
    if (group) {
      group.push(option)
      continue
    }
    groups.set(option.group, [option])
  }
  const canCreate =
    allowCustomValues &&
    customValue.length > 0 &&
    !selectedValues.has(customValue) &&
    !options.some((option) => option.value === customValue)
  const selectedOptions =
    value.length <= 2 ? value.map((item) => options.find((option) => option.value === item)) : []
  const wrapLabels = selectedOptions.some((option) => option?.selectedLabel)
  const triggerLabel =
    value.length === 0
      ? placeholder
      : selectedOptions.length > 0
        ? selectedOptions.map((option, index) => {
            const item = value[index]
            if (!option) {
              return (
                <Fragment key={item}>
                  {index > 0 ? ", " : null}
                  {item}
                </Fragment>
              )
            }
            if (option.selectedLabel) return <Fragment key={item}>{option.selectedLabel}</Fragment>
            const BadgeIcon = option.badgeIcon
            return (
              <span className="flex min-w-0 items-center gap-1" key={item}>
                {index > 0 ? ", " : null}
                <TruncatedText className="min-w-0 flex-1" value={option.label} />
                {option.badge ? (
                  <span className="inline-flex max-w-40 min-w-0 shrink-[10] items-center gap-1 truncate text-muted-foreground">
                    <span aria-hidden="true">·</span>
                    {BadgeIcon ? <BadgeIcon aria-hidden="true" className="size-3.5" /> : null}
                    <span className="truncate">{option.badge}</span>
                  </span>
                ) : null}
              </span>
            )
          })
        : `${value.length} selected`

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          {...triggerProps}
          id={id}
          type="button"
          disabled={disabled}
          role="combobox"
          aria-controls={open ? listId : undefined}
          aria-expanded={open}
          aria-invalid={invalid || undefined}
          className={cn(
            "form-control group/multi-select flex h-8 w-full items-center justify-between gap-1.5 rounded-lg border py-2 pr-2 pl-2.5 text-sm whitespace-nowrap outline-none select-none disabled:cursor-not-allowed disabled:opacity-50 data-placeholder:text-muted-foreground",
            value.length === 0 && "text-muted-foreground",
            wrapLabels && "h-auto min-h-8 py-1",
            className
          )}
        >
          <span
            className={cn(
              "flex min-w-0 items-center gap-1 truncate text-left",
              wrapLabels && "flex-wrap gap-x-3"
            )}
          >
            {triggerLabel}
          </span>
          <ChevronDownIcon className="pointer-events-none size-4 shrink-0 text-muted-foreground transition-transform group-aria-expanded/multi-select:rotate-180" />
        </button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        className={cn(
          "w-[max(var(--radix-popover-trigger-width),24rem)] max-w-[calc(100vw-2rem)] p-0",
          contentClassName
        )}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          onBlurAction?.()
        }}
        sideOffset={8}
      >
        <Command>
          <CommandInput placeholder={searchPlaceholder} value={search} onValueChange={setSearch} />
          <CommandList id={listId}>
            <CommandEmpty>{emptyMessage}</CommandEmpty>
            {canCreate ? (
              <CommandGroup>
                <CommandItem
                  value={customValue}
                  onSelect={() => {
                    onValueChangeAction([...value, customValue].toSorted())
                    setSearch("")
                  }}
                >
                  <PlusIcon />
                  Add {customValue}
                </CommandItem>
              </CommandGroup>
            ) : null}
            {[...groups].map(([group, groupOptions]) => (
              <CommandGroup heading={group} key={group ?? "options"}>
                {groupOptions.map((option) => {
                  const Icon = option.icon
                  const iconElement = option.iconElement
                  const BadgeIcon = option.badgeIcon
                  const checked = selectedValues.has(option.value)
                  const nextValue = checked
                    ? value.filter((item) => item !== option.value)
                    : [...value, option.value].toSorted()

                  return (
                    <CommandItem
                      key={option.value}
                      value={option.value}
                      keywords={[option.label, option.badge ?? "", option.description ?? ""]}
                      disabled={option.disabled}
                      onSelect={() => {
                        if (option.disabled) return
                        onValueChangeAction(nextValue)
                      }}
                    >
                      <Checkbox
                        className="pointer-events-none"
                        checked={checked}
                        disabled={option.disabled}
                        tabIndex={-1}
                      />
                      {option.image !== undefined ? (
                        <Avatar size="sm">
                          <AvatarImage alt="" src={option.image ?? undefined} />
                          <AvatarFallback>{option.initials}</AvatarFallback>
                        </Avatar>
                      ) : (
                        (iconElement ?? (Icon ? <Icon aria-hidden="true" /> : null))
                      )}
                      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                        <TruncatedText value={option.label} />
                        {option.description ? (
                          <span className="text-xs wrap-anywhere whitespace-normal text-muted-foreground">
                            {option.description}
                          </span>
                        ) : null}
                      </span>
                      {option.badge ? (
                        <Badge
                          className="max-w-40 min-w-0 shrink-[10] truncate"
                          variant="secondary"
                        >
                          {BadgeIcon ? (
                            <BadgeIcon aria-hidden="true" data-icon="inline-start" />
                          ) : null}
                          {option.badge}
                        </Badge>
                      ) : null}
                    </CommandItem>
                  )
                })}
              </CommandGroup>
            ))}
          </CommandList>
        </Command>
        {footer}
      </PopoverContent>
    </Popover>
  )
}

export { MultiSelectDropdown }
