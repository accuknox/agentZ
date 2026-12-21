"use client"

import { cn } from "@/lib/utils"
import type { CSSProperties, HTMLAttributes } from "react"
import { memo, useEffect, useMemo, useState } from "react"
import type { BundledLanguage, ThemedToken } from "shiki"
import type { createCodeHighlight } from "./code-highlight"

function renderToken(token: ThemedToken, index: number) {
  const fontStyle = token.fontStyle ?? 0
  const style: CSSProperties = {
    backgroundColor: token.bgColor,
    color: token.color,
    fontStyle: fontStyle & 1 ? "italic" : undefined,
    fontWeight: fontStyle & 2 ? "bold" : undefined,
    textDecoration: fontStyle & 4 ? "underline" : undefined,
    ...token.htmlStyle,
  }

  return (
    <span
      key={index}
      className="dark:bg-(--shiki-dark-bg)! dark:text-(--shiki-dark)!"
      style={style}
    >
      {token.content}
    </span>
  )
}

type CodeBlockProps = HTMLAttributes<HTMLDivElement> & {
  code: string
  language: BundledLanguage
  showLineNumbers?: boolean
  streaming?: boolean
}

type CodeHighlight = Awaited<ReturnType<typeof createCodeHighlight>>

const CodeLine = memo(function CodeLine({
  line,
  showLineNumbers,
}: {
  line: ThemedToken[] | string
  showLineNumbers: boolean
}) {
  return (
    <span
      className={
        showLineNumbers
          ? "block before:mr-4 before:inline-block before:w-8 before:text-right before:font-mono before:text-muted-foreground/50 before:content-[counter(line)] before:select-none before:[counter-increment:line]"
          : "block"
      }
    >
      {line.length === 0 ? "\n" : typeof line === "string" ? line : line.map(renderToken)}
    </span>
  )
})

const CodeBlockContent = ({
  code,
  language,
  streaming,
  showLineNumbers,
}: Required<Pick<CodeBlockProps, "code" | "language" | "streaming" | "showLineNumbers">>) => {
  const [loaded, setLoaded] = useState<{ language: BundledLanguage; renderer: CodeHighlight }>()

  useEffect(() => {
    let cancelled = false
    let renderer: CodeHighlight | undefined
    import("./code-highlight")
      .then(({ createCodeHighlight }) => createCodeHighlight(language))
      .then((result) => {
        if (cancelled) return
        renderer = result
        setLoaded({ language, renderer })
      })
      .catch((error) => console.error("Failed to load highlighter:", error))
    return () => {
      cancelled = true
      renderer?.dispose?.()
    }
  }, [language])

  const lines = useMemo(() => {
    if (loaded?.language !== language) return code.split("\n")
    try {
      return loaded.renderer.highlight(code, streaming)
    } catch {
      return code.split("\n")
    }
  }, [code, language, loaded, streaming])

  return (
    <div className="relative max-w-full overflow-auto">
      <pre className="m-0 p-4 text-sm">
        <code
          className={cn(
            "font-mono text-sm",
            showLineNumbers && "[counter-increment:line_0] [counter-reset:line]"
          )}
        >
          {lines.map((line, lineIndex) => (
            <CodeLine key={lineIndex} line={line} showLineNumbers={showLineNumbers} />
          ))}
        </code>
      </pre>
    </div>
  )
}

export const CodeBlock = ({
  code,
  language,
  showLineNumbers = false,
  streaming = false,
  className,
  children,
  style,
  ...props
}: CodeBlockProps) => (
  <div
    className={cn(
      "group relative w-full overflow-hidden rounded-md border bg-background text-foreground",
      className
    )}
    data-language={language}
    style={{ containIntrinsicSize: "auto 200px", contentVisibility: "auto", ...style }}
    {...props}
  >
    {children}
    <CodeBlockContent
      streaming={streaming}
      code={code}
      language={language}
      showLineNumbers={showLineNumbers}
    />
  </div>
)
