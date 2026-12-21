import {
  codeToTokens,
  githubDark,
  githubLight,
  isSupportedLanguage,
  LiveTokenizer,
} from "@pierre/highlights"
import type { BundledLanguage, ThemedToken } from "shiki"

export async function createCodeHighlight(lang: BundledLanguage) {
  if (!isSupportedLanguage(lang)) {
    const { getSingletonHighlighter } = await import("shiki")
    const themes = { dark: "github-dark", light: "github-light" } as const
    const highlighter = await getSingletonHighlighter({
      langs: [lang],
      themes: Object.values(themes),
    })
    return { highlight: (code: string) => highlighter.codeToTokens(code, { lang, themes }).tokens }
  }

  const options = {
    lang,
    themes: { dark: githubDark, light: githubLight },
    cssVariablePrefix: "--shiki-",
  }
  let live: LiveTokenizer | undefined
  let previous = ""
  let lines: ThemedToken[][] = []

  function dispose() {
    live?.dispose()
    live = undefined
    previous = ""
    lines = []
  }

  function highlight(code: string, streaming: boolean) {
    const crlf = code.includes("\r")
    if (crlf || !code.startsWith(previous)) dispose()
    if (crlf || (!streaming && !live)) return codeToTokens(code, options).tokens

    // A delta can change the last line's tokens. Earlier lines keep their
    // identity so React can skip them without comparing individual tokens.
    live ??= new LiveTokenizer(options)
    const line = live.lineCount - 1
    const start = { line, character: live.getLineLength(line) }
    live.applyEdits([{ range: { start, end: start }, newText: code.slice(previous.length) }])
    previous = code
    lines = lines.slice(0, line)
    for (let i = line; i < live.lineCount; i++) lines.push(live.getLineTokens(i).tokens)
    const result = lines
    if (!streaming) dispose()
    return result
  }

  return { highlight, dispose }
}
