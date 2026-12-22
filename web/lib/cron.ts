const macros: Record<string, string> = {
  "@yearly": "0 0 1 1 *",
  "@annually": "0 0 1 1 *",
  "@monthly": "0 0 1 * *",
  "@weekly": "0 0 * * 0",
  "@daily": "0 0 * * *",
  "@midnight": "0 0 * * *",
  "@hourly": "0 * * * *",
}

// 2023 began on a Sunday, so day d of it is weekday d.
const dayName = (day: number, weekday: "short" | "long" = "short") =>
  new Date(Date.UTC(2023, 0, 1 + day)).toLocaleString("en", { weekday, timeZone: "UTC" })
const monthName = (month: number) =>
  new Date(Date.UTC(2023, month - 1)).toLocaleString("en", { month: "short", timeZone: "UTC" })

type Field = "any" | { step: number } | number[]

/**
 * describeCron says a 5-field cron expression as a short sentence, such as
 * "Weekdays at 16:45 UTC", or returns undefined when it cannot say it plainly.
 * Times of day carry the time zone they are in, when given.
 */
export function describeCron(expression: string, timeZone?: string): string | undefined {
  const fields = (macros[expression.trim()] ?? expression).trim().split(/\s+/)
  if (fields.length !== 5) return
  const [minute, hour, day, month, weekday] = fields
  const minutes = parse(minute, 0, 59)
  const hours = parse(hour, 0, 23)
  const days = describeDays(
    parse(day, 1, 31),
    parse(month, 1, 12, monthName),
    parse(weekday, 0, 7, dayName)
  )
  if (!minutes || !hours || !days) return

  if (Array.isArray(minutes) && Array.isArray(hours) && minutes.length * hours.length <= 4) {
    const times = hours.flatMap((h) => minutes.map((m) => `${pad(h)}:${pad(m)}`))
    return capitalize([`${days.lead} at ${list(times)}`, timeZone].filter(Boolean).join(" "))
  }
  const frequency = describeFrequency(minutes, hours)
  return frequency && capitalize([frequency, days.tail].filter(Boolean).join(" "))
}

/**
 * describeTiming says when a schedule runs: its cron expression as a sentence,
 * or the one time a one-off schedule runs, in the schedule's time zone.
 */
export function describeTiming({
  schedule,
  run_at,
  time_zone: timeZone = "UTC",
}: {
  schedule?: string
  run_at?: string
  time_zone?: string
}) {
  if (run_at) {
    const at = new Date(run_at).toLocaleString("en-GB", {
      timeZone,
      weekday: "short",
      day: "numeric",
      month: "short",
      year: "numeric",
      hour: "2-digit",
      minute: "2-digit",
      hourCycle: "h23",
    })
    return `Once on ${at} ${timeZone}`
  }
  return schedule ? (describeCron(schedule, timeZone) ?? schedule) : ""
}

const capitalize = (sentence: string) => sentence.charAt(0).toUpperCase() + sentence.slice(1)

function describeFrequency(minutes: Field, hours: Field) {
  if (hours === "any") {
    if (minutes === "any") return "every minute"
    if ("step" in minutes)
      return minutes.step === 1 ? "every minute" : `every ${minutes.step} minutes`
  }
  if (!Array.isArray(minutes) || minutes.length !== 1 || Array.isArray(hours)) return
  const [at = 0] = minutes
  const every = hours === "any" || hours.step === 1 ? "every hour" : `every ${hours.step} hours`
  return at ? `${every} at :${pad(at)}` : every
}

function describeDays(day?: Field, month?: Field, weekday?: Field) {
  if (!day || !month || !weekday) return
  if ([day, month, weekday].some((field) => field !== "any" && !Array.isArray(field))) return
  const months = Array.isArray(month) ? span(month, monthName) : undefined
  if (Array.isArray(weekday)) {
    if (day !== "any" || months) return
    const lead = describeWeekdays([...new Set(weekday.map((d) => d % 7))].sort((a, b) => a - b))
    return { lead, tail: `on ${lead}` }
  }
  if (Array.isArray(day)) {
    const days = span(day, String, "–")
    const lead = `day${day.length > 1 ? "s" : ""} ${days} of ${months ?? "the month"}`
    return { lead, tail: `on ${lead}` }
  }
  return months
    ? { lead: `every day in ${months}`, tail: `in ${months}` }
    : { lead: "every day", tail: "" }
}

function describeWeekdays(days: number[]) {
  if (days.join() === "1,2,3,4,5") return "weekdays"
  if (days.join() === "0,6") return "weekends"
  if (days.length === 1) return `${list(days.map((d) => dayName(d, "long")))}s`
  return span(days, dayName)
}

/** parse reads one cron field: a wildcard, a step over it, or a list of values and ranges. */
function parse(
  field = "",
  min: number,
  max: number,
  name?: (value: number) => string
): Field | undefined {
  if (field === "*") return "any"
  const step = /^\*\/(\d+)$/.exec(field)
  if (step) return Number(step[1]) > 0 ? { step: Number(step[1]) } : undefined
  const value = (text: string) => {
    for (let v = min; name && v <= max; v++)
      if (name(v).toLowerCase() === text.toLowerCase()) return v
    return /^\d+$/.test(text) ? Number(text) : NaN
  }
  const values = new Set<number>()
  for (const item of field.split(",")) {
    const [from = NaN, to = from, ...rest] = item.split("-").map(value)
    if (rest.length || !(min <= from && from <= to && to <= max)) return
    for (let v = from; v <= to; v++) values.add(v)
  }
  return [...values].sort((a, b) => a - b)
}

const pad = (value: number) => String(value).padStart(2, "0")

/** span says three or more consecutive values as a range, and anything else as a list. */
function span(values: number[], name: (value: number) => string, to = " to ") {
  const [first = 0, ...rest] = values
  const run = rest.length > 1 && rest.every((value, i) => value === first + i + 1)
  return run ? `${name(first)}${to}${name(first + rest.length)}` : list(values.map((v) => name(v)))
}

function list(items: string[]) {
  return items.length > 1 ? `${items.slice(0, -1).join(", ")} and ${items.at(-1)}` : items.join("")
}
