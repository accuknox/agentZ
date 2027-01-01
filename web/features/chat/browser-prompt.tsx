import { useRef } from "react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import type { BrowserSession } from "./browser-session"

const answers: Record<string, { accept: string; dismiss?: string }> = {
  alert: { accept: "OK" },
  confirm: { accept: "OK", dismiss: "Cancel" },
  prompt: { accept: "OK", dismiss: "Cancel" },
  beforeunload: { accept: "Leave", dismiss: "Stay" },
}

// Native dialogs and file pickers are outside the page stream. Show them over
// the page like the browser would, so the page does not move under the pointer.
export function BrowserPrompt({
  tab,
  control,
  busy,
  uploading,
  action,
  upload,
}: Pick<BrowserSession, "tab" | "busy" | "uploading" | "action" | "upload"> & {
  control: boolean
}) {
  const answer = useRef<HTMLInputElement>(null)
  const files = useRef<HTMLInputElement>(null)
  const dialog = tab?.dialog
  if (!dialog && !tab?.fileChooser) return null
  const labels = dialog && (answers[dialog.type] ?? answers.confirm)
  return (
    <section
      aria-label={dialog ? "Page dialog" : "File request"}
      className="absolute inset-x-0 top-3 z-20 mx-auto w-[min(24rem,calc(100%-1.5rem))] space-y-3 rounded-lg border bg-popover p-3 text-sm text-popover-foreground shadow-lg"
    >
      {dialog ? (
        <form
          className="space-y-3"
          onSubmit={(event) => {
            event.preventDefault()
            void action({ operation: "dialog", accept: true, promptText: answer.current?.value })
          }}
        >
          <p className="max-h-40 overflow-y-auto break-words whitespace-pre-wrap">
            {dialog.message ||
              (dialog.type === "beforeunload"
                ? "Leave this page? Changes you made may not be saved."
                : "The page is waiting for an answer.")}
          </p>
          {dialog.type === "prompt" ? (
            <Input
              key={dialog.message}
              ref={answer}
              aria-label="Dialog answer"
              defaultValue={dialog.defaultValue}
              disabled={!control || busy}
              autoFocus={control}
            />
          ) : null}
          {control && labels ? (
            <div className="flex justify-end gap-2">
              {labels.dismiss ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={busy}
                  onClick={() => void action({ operation: "dialog", accept: false })}
                >
                  {labels.dismiss}
                </Button>
              ) : null}
              <Button type="submit" size="sm" disabled={busy} autoFocus={dialog.type !== "prompt"}>
                {labels.accept}
              </Button>
            </div>
          ) : (
            <p className="text-xs text-muted-foreground">Waiting for an answer.</p>
          )}
        </form>
      ) : (
        <>
          <p>{uploading ? "Uploading..." : "The page asked for files."}</p>
          {control ? (
            <div className="flex justify-end gap-2">
              <Button
                size="sm"
                variant="outline"
                disabled={busy}
                onClick={() => void action({ operation: "upload", paths: [] })}
              >
                Cancel
              </Button>
              <Button size="sm" disabled={busy} autoFocus onClick={() => files.current?.click()}>
                Choose files
              </Button>
              <input
                ref={files}
                type="file"
                multiple
                hidden
                onChange={(event) => {
                  void upload(Array.from(event.currentTarget.files ?? []))
                  event.currentTarget.value = ""
                }}
              />
            </div>
          ) : null}
        </>
      )}
    </section>
  )
}
