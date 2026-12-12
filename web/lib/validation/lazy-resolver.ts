import type { FieldErrors, FieldValues, Resolver } from "react-hook-form"
import { toast } from "sonner"

export function lazyResolver<T extends FieldValues>(load: () => Promise<Resolver<T>>): Resolver<T> {
  return async (...args) => {
    const resolve = await load().catch(() => undefined)
    if (!resolve) {
      const message = "Could not load form validation. Try again."
      toast.error(message)
      const errors: FieldErrors<T> = {}
      errors.root = { load: { type: "load", message } }
      return { values: {}, errors }
    }
    return resolve(...args)
  }
}
