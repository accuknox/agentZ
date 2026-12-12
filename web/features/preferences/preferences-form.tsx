"use client"

import * as React from "react"
import { toast } from "sonner"
import { useTheme } from "next-themes"
import { Monitor, Moon, Sun, CircleAlert } from "lucide-react"
import type { ThemePreference, UserPreferences } from "@/data/user-preferences"
import { SegmentedControl } from "@/components/interior/segmented-control"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { savePreferencesAction, type PreferencesFormState } from "./actions"
import { Alert, AlertDescription } from "@/components/ui/alert"

type Preference = keyof UserPreferences
type Toggle = Exclude<Preference, "theme" | "followUpBehavior">

const rows: { key: Preference; title: string; description: string }[] = [
  { key: "theme", title: "Theme", description: "We save this choice to your account." },
  {
    key: "hideLeftNavScrollbar",
    title: "Hide left nav scrollbar",
    description: "Hide the scrollbar in the sidebar navigation.",
  },
  {
    key: "updateSandbox",
    title: "Auto-accept allowed host suggestions",
    description: "Automatically add secret hosts to the agent sandbox when creating a secret.",
  },
  {
    key: "showTourButton",
    title: "Show tour button",
    description: "Show the “Take a tour” button in the sidebar.",
  },
  {
    key: "showReasoningAndTools",
    title: "Show reasoning and tool calls",
    description:
      "Show expandable reasoning and tool activity in chats. Always enabled in coding workspaces.",
  },
  {
    key: "followUpBehavior",
    title: "Follow-up messages",
    description: "Enter uses your choice while responding. Ctrl+Enter uses the other action.",
  },
]

function PreferenceRows({
  children,
  control,
}: {
  children?: React.ReactNode
  control: (key: Preference) => React.ReactNode
}) {
  return (
    <section className="flex flex-col gap-2 px-4 pb-6 md:px-6">
      {rows.map(({ key, title, description }) => (
        <div className="flex items-start justify-between gap-6 py-2" key={key}>
          <div className="min-w-0 space-y-1">
            <h2 className="text-base font-semibold" id={`preference-${key}`}>
              {title}
            </h2>
            <p className="text-sm text-muted-foreground" id={`preference-${key}-description`}>
              {description}
            </p>
          </div>
          {control(key)}
        </div>
      ))}
      {children}
    </section>
  )
}

export function PreferencesSkeleton() {
  return (
    <div aria-busy="true" aria-label="Loading preferences" role="status">
      <PreferenceRows
        control={(key) => {
          switch (key) {
            case "theme":
              return <Skeleton className="h-8 w-30 shrink-0 rounded-lg sm:w-60.5" />
            case "followUpBehavior":
              return <Skeleton className="h-8 w-31 shrink-0 rounded-lg" />
            default:
              return <Skeleton className="h-[18.4px] w-8 shrink-0 rounded-full" />
          }
        }}
      />
    </div>
  )
}

/**
 * PreferencesForm renders autosaved user preferences.
 */
export function PreferencesForm({ initialState }: { initialState: PreferencesFormState }) {
  const { setTheme } = useTheme()
  const [state, action, pending] = React.useActionState(
    async (state: PreferencesFormState, formData: FormData) => {
      try {
        const result = await savePreferencesAction(state, formData)
        if (result.saved) toast.success("Preferences updated", { id: "preferences-updated" })
        return result
      } catch {
        return {
          error: "Could not save preferences. Try again.",
          preferences: state.preferences,
        }
      }
    },
    initialState
  )
  const [preferences, setPreferences] = React.useOptimistic(state.preferences)

  React.useEffect(() => {
    setTheme(preferences.theme)
  }, [preferences.theme, setTheme])

  function updatePreferences(next: UserPreferences) {
    const formData = new FormData()
    for (const [key, value] of Object.entries(next)) formData.set(key, String(value))

    React.startTransition(() => {
      setPreferences(next)
      action(formData)
    })
  }

  const toggle = (key: Toggle) => (
    <Switch
      aria-describedby={`preference-${key}-description`}
      aria-labelledby={`preference-${key}`}
      checked={preferences[key]}
      disabled={pending}
      onCheckedChange={(checked) => updatePreferences({ ...preferences, [key]: checked })}
    />
  )

  return (
    <PreferenceRows
      control={(key) => {
        switch (key) {
          case "theme":
            return (
              <SegmentedControl<ThemePreference>
                label="Theme"
                className="shrink-0"
                disabled={pending}
                value={preferences.theme}
                onValueChange={(theme) => updatePreferences({ ...preferences, theme })}
                options={[
                  {
                    value: "system",
                    label: (
                      <>
                        <Monitor />
                        <span className="sr-only sm:not-sr-only">System</span>
                      </>
                    ),
                  },
                  {
                    value: "light",
                    label: (
                      <>
                        <Sun />
                        <span className="sr-only sm:not-sr-only">Light</span>
                      </>
                    ),
                  },
                  {
                    value: "dark",
                    label: (
                      <>
                        <Moon />
                        <span className="sr-only sm:not-sr-only">Dark</span>
                      </>
                    ),
                  },
                ]}
              />
            )
          case "followUpBehavior":
            return (
              <SegmentedControl
                label="Follow-up messages"
                className="shrink-0"
                disabled={pending}
                value={preferences.followUpBehavior}
                onValueChange={(followUpBehavior) =>
                  updatePreferences({ ...preferences, followUpBehavior })
                }
                options={[
                  { value: "steer", label: "Steer" },
                  { value: "queue", label: "Queue" },
                ]}
              />
            )
          default:
            return toggle(key)
        }
      }}
    >
      {state.error ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>{state.error}</AlertDescription>
        </Alert>
      ) : null}
    </PreferenceRows>
  )
}
