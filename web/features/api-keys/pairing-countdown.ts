export function pairingCountdown(startedAt: number, now: number) {
  const seconds = Math.ceil((startedAt + 5 * 60_000 - now) / 1000)
  if (seconds <= 0) return null
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`
}
