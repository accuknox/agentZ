import { createContext, useContext, useState, type ComponentType, type ReactNode } from "react"
import { AnimatePresence, motion, useReducedMotion, type HTMLMotionProps } from "motion/react"

type OpenProps = {
  open?: boolean
  defaultOpen?: boolean
  onOpenChange?: (open: boolean) => void
  children?: ReactNode
}

export function animatedOverlay<Props extends OpenProps>(Primitive: ComponentType<Props>) {
  const Open = createContext(false)

  function Root(props: Props) {
    const { open: controlled, defaultOpen = false, onOpenChange, children } = props
    const [internal, setInternal] = useState(defaultOpen)
    const open = controlled ?? internal
    return (
      <Primitive
        {...props}
        open={open}
        defaultOpen={undefined}
        onOpenChange={(next: boolean) => {
          if (controlled === undefined) setInternal(next)
          onOpenChange?.(next)
        }}
      >
        <Open value={open}>{children}</Open>
      </Primitive>
    )
  }

  function Presence({ children }: { children: ReactNode }) {
    const open = useContext(Open)
    return <AnimatePresence>{open ? children : null}</AnimatePresence>
  }

  return { Root, Presence }
}

export function OverlayPanel(props: HTMLMotionProps<"div">) {
  const reduced = useReducedMotion()
  return (
    <motion.div
      {...props}
      initial={{ opacity: 0, scale: 0.96 }}
      animate={{ opacity: 1, scale: 1 }}
      exit={{ opacity: 0, scale: 0.96 }}
      transition={
        reduced ? { duration: 0 } : { type: "spring", stiffness: 520, damping: 38, mass: 0.45 }
      }
    />
  )
}
