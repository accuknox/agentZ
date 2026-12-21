type NewSessionGreetingProps = {
  projectName?: string
  firstName?: string
  greetingIndex?: number
}

const greetingTemplates = [
  "Welcome back, {name}.",
  "What can I help you with today, {name}?",
  "What would you like to work on, {name}?",
  "Where should we start, {name}?",
  "What's next on your list, {name}?",
] as const

const projectGreetings = [
  "What's next for",
  "Where should we start with",
  "What would you like to change in",
  "Have something in mind for",
  "What needs attention in",
] as const

/**
 * NewSessionGreeting keeps the new-chat state focused on the prompt instead of
 * creating a separate empty-state card.
 */
export function NewSessionGreeting({
  projectName,
  firstName,
  greetingIndex = 0,
}: NewSessionGreetingProps) {
  const greetings = projectName ? projectGreetings : greetingTemplates
  const template = greetings[greetingIndex % greetings.length] ?? greetings[0]
  let greeting = "How can I help?"
  if (projectName) greeting = `${template} ${projectName}?`
  else if (firstName) greeting = template.replace("{name}", () => firstName)

  return (
    <div className="pointer-events-none flex min-h-16 items-center justify-center px-4 text-center @xl/chat:min-h-9">
      <h1 className="min-w-0 text-2xl font-semibold tracking-tight text-balance wrap-anywhere text-foreground @xl/chat:text-3xl">
        {greeting}
      </h1>
    </div>
  )
}
