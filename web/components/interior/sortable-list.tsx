import {
  closestCenter,
  DndContext,
  KeyboardSensor,
  MouseSensor,
  TouchSensor,
  useSensor,
  useSensors,
} from "@dnd-kit/core"
import { restrictToParentElement, restrictToVerticalAxis } from "@dnd-kit/modifiers"
import {
  SortableContext,
  sortableKeyboardCoordinates,
  verticalListSortingStrategy,
} from "@dnd-kit/sortable"
import { useId, type ReactNode } from "react"

export function SortableList({
  items,
  disabled,
  onMove,
  onStart,
  children,
}: {
  items: string[]
  disabled?: boolean
  onMove: (from: number, to: number) => void
  onStart?: () => void
  children: ReactNode
}) {
  const id = useId()
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 6 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates })
  )

  return (
    <DndContext
      id={id}
      sensors={sensors}
      collisionDetection={closestCenter}
      modifiers={[restrictToVerticalAxis, restrictToParentElement]}
      onDragStart={onStart}
      onDragEnd={({ active, over }) => {
        if (disabled || !over || active.id === over.id) return
        const from = items.indexOf(String(active.id))
        const to = items.indexOf(String(over.id))
        if (from >= 0 && to >= 0) onMove(from, to)
      }}
    >
      <SortableContext items={items} strategy={verticalListSortingStrategy}>
        {children}
      </SortableContext>
    </DndContext>
  )
}
