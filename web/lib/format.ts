import dayjs from "dayjs"
import advancedFormat from "dayjs/plugin/advancedFormat"
import customParseFormat from "dayjs/plugin/customParseFormat"
import duration from "dayjs/plugin/duration"
import localizedFormat from "dayjs/plugin/localizedFormat"
import relativeTime from "dayjs/plugin/relativeTime"
import timezone from "dayjs/plugin/timezone"
import utc from "dayjs/plugin/utc"

dayjs.extend(advancedFormat)
dayjs.extend(customParseFormat)
dayjs.extend(duration)
dayjs.extend(localizedFormat)
dayjs.extend(relativeTime)
dayjs.extend(utc)
dayjs.extend(timezone)

export { dayjs }

// ECMA-402 exposes CLDR time-zone names, some of which IANA has superseded.
// These aliases are the entries whose CLDR canonical name differs from IANA's.
const ianaTimeZones: Record<string, string> = {
  "Africa/Asmera": "Africa/Asmara",
  "America/Argentina/ComodRivadavia": "America/Argentina/Catamarca",
  "America/Buenos_Aires": "America/Argentina/Buenos_Aires",
  "America/Catamarca": "America/Argentina/Catamarca",
  "America/Coral_Harbour": "America/Atikokan",
  "America/Cordoba": "America/Argentina/Cordoba",
  "America/Fort_Wayne": "America/Indiana/Indianapolis",
  "America/Godthab": "America/Nuuk",
  "America/Indianapolis": "America/Indiana/Indianapolis",
  "America/Jujuy": "America/Argentina/Jujuy",
  "America/Louisville": "America/Kentucky/Louisville",
  "America/Mendoza": "America/Argentina/Mendoza",
  "America/Rosario": "America/Argentina/Cordoba",
  "Asia/Calcutta": "Asia/Kolkata",
  "Asia/Katmandu": "Asia/Kathmandu",
  "Asia/Rangoon": "Asia/Yangon",
  "Asia/Saigon": "Asia/Ho_Chi_Minh",
  "Atlantic/Faeroe": "Atlantic/Faroe",
  "Europe/Kiev": "Europe/Kyiv",
  "Europe/Uzhgorod": "Europe/Kyiv",
  "Europe/Zaporozhye": "Europe/Kyiv",
  "Pacific/Enderbury": "Pacific/Kanton",
  "Pacific/Ponape": "Pacific/Pohnpei",
  "Pacific/Truk": "Pacific/Chuuk",
  "Pacific/Yap": "Pacific/Chuuk",
  "US/East-Indiana": "America/Indiana/Indianapolis",
}

/** ianaTimeZone maps a CLDR time-zone name to the IANA name the gateway expects. */
function ianaTimeZone(timeZone: string) {
  return ianaTimeZones[timeZone] ?? timeZone
}

/** guessTimeZone returns the browser's time zone by its IANA name. */
export function guessTimeZone() {
  return ianaTimeZone(Intl.DateTimeFormat().resolvedOptions().timeZone)
}

/** timeZoneNames lists every supported IANA time zone, including UTC. */
export function timeZoneNames() {
  const names = Intl.supportedValuesOf("timeZone").map(ianaTimeZone)
  return [...new Set(["UTC", ...names])].sort()
}

const compactNumberFormatter = new Intl.NumberFormat("en", {
  notation: "compact",
  maximumFractionDigits: 1,
})

/** formatCompactNumber keeps counts and token displays consistent. */
export function formatCompactNumber(value: number | null) {
  if (value === null) return "Unknown"
  return compactNumberFormatter.format(value)
}

/** formatByteSize keeps attachment limits readable with shared units. */
export function formatByteSize(bytes: number) {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${Math.ceil(bytes / 1024)} KB`

  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

/** formatTimestamp renders the shared absolute date and time display. */
export function formatTimestamp(value: Date | string) {
  const date = dayjs(value)
  if (!date.isValid()) {
    return "_"
  }

  return date.format("lll")
}

/** formatAge renders relative time labels for table age columns. */
export function formatAge(value: Date | string | null | undefined) {
  if (!value) {
    return "_"
  }

  const date = dayjs(value)
  if (!date.isValid()) {
    return "_"
  }

  return date.fromNow()
}

/**
 * formatRecentTimestamp keeps dense lens views readable by showing recent
 * timestamps relatively and older timestamps absolutely.
 */
export function formatRecentTimestamp(
  value: Date | string,
  absoluteFormat = "MMM D, YYYY, h:mm A"
) {
  const date = dayjs(value)
  if (!date.isValid()) {
    return String(value)
  }

  if (dayjs().diff(date, "hour", true) < 48) {
    return date.fromNow()
  }

  return date.format(absoluteFormat)
}

/** formatShortAge compresses age labels for narrow sidebar cells. */
export function formatShortAge(value: number) {
  const time = dayjs(value)
  const now = dayjs()
  const minute = now.diff(time, "minute")
  if (minute < 1) return "now"
  if (minute < 60) return `${minute}m`

  const hour = now.diff(time, "hour")
  if (hour < 24) return `${hour}h`

  const day = now.diff(time, "day")
  if (day < 7) return `${day}d`

  const week = now.diff(time, "week")
  if (week < 5) return `${week}w`

  const month = now.diff(time, "month")
  if (month < 12) return `${month}mo`

  return `${now.diff(time, "year")}y`
}

/** formatDurationMs renders telemetry durations in milliseconds or seconds. */
export function formatDurationMs(durationMs: number) {
  if (durationMs < 1000) {
    return `${Math.round(durationMs)} ms`
  }

  return `${dayjs.duration(durationMs).asSeconds().toFixed(2)} s`
}

/** elapsedSeconds rounds a span of milliseconds up to whole seconds, as the gateway's durations do. */
export function elapsedSeconds(milliseconds: number) {
  return Math.max(0, Math.ceil(milliseconds / 1000))
}

/** formatDurationSeconds renders workflow run durations in compact units. */
export function formatDurationSeconds(durationSeconds: number) {
  const value = dayjs.duration(durationSeconds, "seconds")
  const hours = Math.floor(value.asHours())
  const minutes = value.minutes()
  const seconds = value.seconds()

  if (hours > 0) {
    return `${hours}h ${minutes}m`
  }
  if (minutes > 0) {
    return `${minutes}m ${seconds}s`
  }

  return `${seconds}s`
}

const binaryUnits = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"]

export function formatBinary(value: number, formatter: Intl.NumberFormat) {
  let index = 0
  while (value >= 1024 && index < binaryUnits.length - 1) {
    value /= 1024
    index++
  }
  return {
    number: value > 0 && value < 0.001 ? "~0" : formatter.format(value),
    unit: binaryUnits[index],
  }
}
