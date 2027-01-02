import { PromptInputButton } from "@/components/ai-elements/prompt-input"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Dialog, DialogContent, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import type { ProviderModelItem } from "@/data/types"
import { ProviderIcons } from "@/features/inference/providers/provider-shared"
import { Skeleton } from "@/components/ui/skeleton"
import { cn } from "@/lib/utils"
import { CheckIcon, ChevronDownIcon, GaugeIcon, Settings2Icon } from "lucide-react"
import { DEFAULT_REASONING_LEVEL } from "./use-chat-models"

export function ModelSelector({
  modelSelectorOpen,
  setModelSelectorOpen,
  modelBrands,
  loading,
  models,
  chefs,
  selectedModel,
  selectedReasoningLevel,
  handleModelSelect,
  handleReasoningLevelChange,
  live,
  promptMobile,
  inputDisabled,
}: {
  modelSelectorOpen: boolean
  setModelSelectorOpen: (open: boolean) => void
  modelBrands: ReadonlyMap<string, string[]>
  loading: boolean
  models: ProviderModelItem[]
  chefs: string[]
  selectedModel?: ProviderModelItem
  selectedReasoningLevel: string
  handleModelSelect: (id: string) => void
  handleReasoningLevelChange: (value: string) => void
  live: boolean
  promptMobile: boolean
  inputDisabled: boolean
}) {
  if (live && loading)
    return (
      <Skeleton
        aria-label="Loading models"
        className="h-4 w-24 max-w-full bg-border @xl/chat:w-36"
      />
    )
  const selectedModelID = selectedModel?.id ?? ""
  const reasoningVariants = selectedModel?.variants ?? []
  return (
    <Dialog onOpenChange={setModelSelectorOpen} open={live && modelSelectorOpen}>
      <div
        className={cn(
          "hidden min-w-0 items-center justify-start gap-2",
          !promptMobile && (live || selectedModel) && "@xl/chat:flex"
        )}
      >
        <DialogTrigger asChild>
          <PromptInputButton
            className="h-8 max-w-56 min-w-0 shrink justify-start px-1.5 text-muted-foreground"
            disabled={inputDisabled || !live}
          >
            <ProviderIcons providers={modelBrands.get(selectedModelID) ?? []} />
            <span className="flex-1 truncate text-left">{selectedModel?.name || "Model"}</span>
            <ChevronDownIcon data-icon="inline-end" />
          </PromptInputButton>
        </DialogTrigger>
        {reasoningVariants.length > 0 ? (
          <Select
            disabled={inputDisabled || !live}
            onValueChange={handleReasoningLevelChange}
            value={selectedReasoningLevel}
          >
            <SelectTrigger
              aria-label="Reasoning level"
              className="h-8 min-w-16 gap-1.5 px-2 text-muted-foreground hover:text-foreground data-[state=open]:text-foreground"
              size="sm"
              variant="ghost"
            >
              <GaugeIcon />
              <SelectValue placeholder="Reasoning" />
            </SelectTrigger>
            <SelectContent align="end" position="popper" side="top" sideOffset={8}>
              <SelectGroup>
                <SelectItem value={DEFAULT_REASONING_LEVEL}>Default</SelectItem>
                {reasoningVariants.map((variant) => (
                  <SelectItem key={variant} value={variant}>
                    {variant.charAt(0).toUpperCase() + variant.slice(1)}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        ) : null}
      </div>
      <div className={cn("min-w-0 justify-start", promptMobile ? "flex" : "flex @xl/chat:hidden")}>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <PromptInputButton
              aria-label="Chat options"
              className="h-8 max-w-full min-w-0 justify-start gap-1.5 px-1 text-muted-foreground"
              disabled={inputDisabled || !live}
            >
              <Settings2Icon />
              <span className="max-w-40 truncate">{selectedModel?.name ?? "Model"}</span>
            </PromptInputButton>
          </DropdownMenuTrigger>
          <DropdownMenuContent
            align="end"
            className="w-72 max-w-[calc(100vw-2rem)]"
            side="top"
            sideOffset={8}
          >
            <DropdownMenuGroup>
              <DropdownMenuItem
                disabled={inputDisabled}
                onSelect={() => setModelSelectorOpen(true)}
              >
                <ProviderIcons providers={modelBrands.get(selectedModelID) ?? []} />
                <span className="min-w-0 flex-1 truncate">{selectedModel?.name ?? "Model"}</span>
              </DropdownMenuItem>
            </DropdownMenuGroup>
            {reasoningVariants.length > 0 ? (
              <>
                <DropdownMenuSeparator />
                <DropdownMenuGroup>
                  <DropdownMenuLabel>Reasoning</DropdownMenuLabel>
                  <DropdownMenuRadioGroup
                    onValueChange={handleReasoningLevelChange}
                    value={selectedReasoningLevel}
                  >
                    <DropdownMenuRadioItem disabled={inputDisabled} value={DEFAULT_REASONING_LEVEL}>
                      Default
                    </DropdownMenuRadioItem>
                    {reasoningVariants.map((variant) => (
                      <DropdownMenuRadioItem
                        className="capitalize"
                        disabled={inputDisabled}
                        key={variant}
                        value={variant}
                      >
                        {variant}
                      </DropdownMenuRadioItem>
                    ))}
                  </DropdownMenuRadioGroup>
                </DropdownMenuGroup>
              </>
            ) : null}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      <DialogContent
        aria-describedby={undefined}
        className="border-none! p-0 outline! outline-border! outline-solid!"
      >
        <DialogTitle className="sr-only">Model Selector</DialogTitle>
        <Command className="**:data-[slot=command-input-wrapper]:h-auto">
          <CommandInput className="h-auto py-3.5" placeholder="Search models..." />
          <CommandList>
            <CommandEmpty>No models found.</CommandEmpty>
            {chefs.map((chef) => (
              <CommandGroup heading={chef} key={chef}>
                {models
                  .filter((item) => item.chef === chef)
                  .map((item) => (
                    <CommandItem key={item.id} onSelect={handleModelSelect} value={item.id}>
                      <ProviderIcons providers={modelBrands.get(item.id) ?? []} />
                      <span className="flex-1 truncate text-left">{item.name}</span>
                      {selectedModelID === item.id ? (
                        <CheckIcon className="ml-auto" />
                      ) : (
                        <div className="ml-auto size-4" />
                      )}
                    </CommandItem>
                  ))}
              </CommandGroup>
            ))}
          </CommandList>
        </Command>
      </DialogContent>
    </Dialog>
  )
}
