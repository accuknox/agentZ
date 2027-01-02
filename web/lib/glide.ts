import { flushSync } from "react-dom"

const nextFrame = () => new Promise(requestAnimationFrame)

/** Moves between two layouts in one motion. */
export function glide(change: () => void) {
  if (!document.startViewTransition || matchMedia("(prefers-reduced-motion: reduce)").matches) {
    change()
    return
  }
  const transition = document.startViewTransition(() => flushSync(change))
  // The transcript measures its rows again after a width change, which takes it up to three frames.
  // The old layout stays on top until then, so that correction is never seen.
  const play = async () => {
    await transition.ready
    const motion = document
      .getAnimations()
      .filter(
        ({ effect }) =>
          effect instanceof KeyframeEffect && effect.pseudoElement?.startsWith("::view-transition")
      )
    for (const animation of motion) animation.pause()
    for (let frame = 0; frame < 3; frame++) await nextFrame()
    for (const animation of motion) animation.play()
  }
  // A newer change skips this one and shows its own motion.
  play().catch(() => {})
}
