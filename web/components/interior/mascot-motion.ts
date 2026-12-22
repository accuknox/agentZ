import { mascots } from "@/features/agents/mascots"

export const presenceStates = [
  "idle",
  "thinking",
  "working",
  "waiting",
  "waking",
  "starting",
  "unwell",
] as const
export type PresenceState = (typeof presenceStates)[number]

// The gaze leads. The fold flexes under the head while the base stays planted.
type Pose = [offset: number, look: number, lean: number, dip: number]
const gestures: Record<Exclude<PresenceState, "idle">, Pose[]> = {
  thinking: [
    [0, 0, 0, 0],
    [0.12, -10, 0, 0],
    [0.36, -10, -4, 3],
    [0.58, -10, -4, 3],
    [0.66, 2, -4, 3],
    [1, 0, 0, 0],
  ],
  working: [
    [0, 0, 0, 0],
    [0.1, -12, -2, 3],
    [0.33, 5, 3, 4],
    [0.41, 5, 3, 4],
    [0.51, -12, -3, 8],
    [0.75, 3, 2, 7],
    [1, 0, 0, 0],
  ],
  waiting: [
    [0, 9, 3, 8],
    [0.28, 0, 2, 5],
    [0.66, 0, -2, -2],
    [1, 0, 0, 0],
  ],
  waking: [
    [0, 0, -3, 15],
    [0.34, 0, -3, 13],
    [0.78, 0, 1, -2],
    [1, 0, 0, 0],
  ],
  starting: [
    [0, 0, 0, 6],
    [0.32, -6, -2, 2],
    [0.7, 5, 2, 0],
    [1, 0, 0, 0],
  ],
  unwell: [
    [0, 0, 0, -5],
    [0.45, 0, -3, 6],
    [1, 0, 0, 0],
  ],
}

export function mascotMotion(breed: keyof typeof mascots, state: PresenceState) {
  const { path, fold, period } = mascots[breed]
  const tracks: Record<string, Keyframe[]> = {}
  if (state === "idle") return { tracks, duration: 0 }
  const duration = {
    thinking: period * 1.35,
    working: period * 0.7,
    waiting: 440,
    waking: 1250,
    starting: 800,
    unwell: 500,
  }[state]
  const deformable = CSS.supports("d", 'path("M0 0L1 1")')
  const flex = { mochi: 1.15, ziglet: 0.7, slinky: 1.6, mallow: 1, pip: 1.2, pi: 0.85 }[breed]
  for (const [offset, look, lean, dip] of gestures[state]) {
    const crouch = dip * flex
    function add(part: string, frame: Keyframe) {
      const track = (tracks[part] ??= [])
      track.push({ offset, easing: "cubic-bezier(.33,0,.24,1)", ...frame })
    }
    function deform(d: string) {
      return d.replace(/(\d+) (\d+)/g, (_, a, b) => {
        const weight = Math.max(0, Math.min(1, (114 - Number(b)) / 68))
        return `${Number(a) + weight * lean} ${Number(b) + weight * crouch}`
      })
    }
    if (deformable) {
      add("shape", { d: `path("${deform(path)}")` })
      add("fold", { d: `path("${deform(fold)}")` })
    }
    add("body", {
      transform: `rotate(${lean * 0.6}deg) scaleY(${1 - crouch * (deformable ? 0.0015 : 0.008)})`,
    })
    add("face", {
      transform: `translate(${look + (deformable ? lean : 0)}px,${deformable ? crouch : 0}px)`,
    })
  }
  if (state === "waking")
    tracks.eyelid = [0.12, 0.12, 0.55, 0.18, 0.84, 1].map((scale) => ({
      transform: `scaleY(${scale})`,
    }))
  return { tracks, duration }
}
