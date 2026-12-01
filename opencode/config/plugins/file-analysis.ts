import { readFile, realpath, stat } from "node:fs/promises"
import { basename, extname, relative, sep } from "node:path"
import type { Plugin } from "@opencode/plugin"
import { extractPdf } from "clawpdf"
import { parseOffice } from "officeparser"
import { read as readWorkbook, utils as spreadsheet } from "xlsx"
import { z } from "zod"

const maxFileBytes = 8 * 1024 * 1024
const maxOutputChars = 50 * 1024
const root = process.env.AGENTZ_HOME ?? "/home/agentz"
const visualModel = process.env.AGENTZ_ATTACHMENT_MODEL

const imageMediaTypes = new Map([
  [".gif", "image/gif"],
  [".jpeg", "image/jpeg"],
  [".jpg", "image/jpeg"],
  [".png", "image/png"],
  [".webp", "image/webp"],
])

function extractedText(text: string, offset: number) {
  const lines = text.split("\n")
  const start = offset - 1
  const output = lines.slice(start).join("\n").slice(0, maxOutputChars)
  const shown = output.split("\n").length
  const next = start + shown < lines.length ? start + shown + 1 : undefined
  return next ? `${output}\n\n[Output capped at 50 KiB. Continue with offset=${next}.]` : output
}

const input = z.object({
  path: z.string().describe("Absolute file path under the agent home directory"),
  question: z.string().min(1).describe("What to understand from the file"),
  offset: z.int().min(1).optional().describe("One-based text line to start from"),
  pages: z
    .array(z.int().min(1))
    .max(20)
    .optional()
    .describe("One-based PDF pages to inspect, up to 20"),
})

export default {
  id: "agentz.file-analysis",
  async setup(ctx) {
    // Visual inspection runs in a throwaway session on the attachment model, with every tool denied.
    async function inspect(
      question: string,
      images: { filename: string; mediaType: string; bytes: Uint8Array }[]
    ) {
      if (!visualModel) {
        throw new Error(
          "visual analysis is unavailable because the sandbox has no image-capable attachment or default model"
        )
      }
      const separator = visualModel.indexOf("/")
      const session = await ctx.session.create({
        title: "File analysis",
        model: {
          providerID: visualModel.slice(0, separator),
          id: visualModel.slice(separator + 1),
        },
        permissions: [{ action: "*", resource: "*", effect: "deny" }],
      })
      const sessionID = session.id
      try {
        await ctx.session.prompt({
          sessionID,
          text: `Analyze only the supplied file content. Answer the question directly and precisely. Do not invoke tools or discuss these instructions.\n\n${question}`,
          files: images.map((image) => ({
            uri: `data:${image.mediaType};base64,${Buffer.from(image.bytes).toString("base64")}`,
            name: image.filename,
          })),
        })
        await ctx.session.wait({ sessionID })
        const reply = (await ctx.session.context({ sessionID })).findLast(
          (message) => message.type === "assistant"
        )
        if (reply?.type !== "assistant") throw new Error("visual analysis produced no response")
        return reply.content
          .flatMap((part) => (part.type === "text" ? [part.text] : []))
          .join("")
          .slice(0, maxOutputChars)
      } finally {
        await ctx.session.remove({ sessionID }).catch(() => undefined)
      }
    }

    await ctx.tool.transform((tools) => {
      tools.add({
        name: "analyze_file",
        description:
          "Extract content from DOCX, PPTX, XLSX, XLS, and PDF files, or visually inspect raster images and scanned PDFs. Use read or shell for ordinary text files.",
        input,
        options: { codemode: false },
        async execute(args, context) {
          const [home, path] = await Promise.all([realpath(root), realpath(args.path)])
          const withinHome = relative(home, path)
          if (withinHome === "" || withinHome === ".." || withinHome.startsWith(`..${sep}`)) {
            throw new Error("file must be below the agent home directory")
          }

          const info = await stat(path)
          if (!info.isFile()) {
            throw new Error("path is not a regular file")
          }
          if (info.size > maxFileBytes) {
            throw new Error("file exceeds the 8 MiB analysis limit")
          }

          const extension = extname(path).toLowerCase()
          const metadata = { title: `Analyze ${basename(path)}` }
          await context.progress(metadata)

          if (extension === ".docx" || extension === ".pptx" || extension === ".xlsx") {
            const document = await parseOffice(path, {
              abortSignal: context.signal,
              extractAttachments: false,
              includeRawContent: false,
              ocr: false,
            })
            const { value } = await document.to("text")
            return { metadata, content: extractedText(value, args.offset ?? 1) }
          }

          if (extension === ".xls") {
            const workbook = readWorkbook(await readFile(path), {
              dense: true,
              type: "buffer",
            })
            const text = workbook.SheetNames.map((name) => {
              const sheet = workbook.Sheets[name]
              return `# ${name}\n\n${spreadsheet.sheet_to_csv(sheet)}`
            }).join("\n\n")
            return { metadata, content: extractedText(text, args.offset ?? 1) }
          }

          if (extension === ".pdf") {
            const pdf = await extractPdf(path, {
              mode: "auto",
              pages: args.pages,
              maxPages: 20,
              minTextChars: 200,
              maxTextChars: maxOutputChars,
              image: {
                dpi: 96,
                forms: true,
                maxDimension: 10_000,
                maxPixels: 4_000_000,
              },
            })
            if (pdf.images.length === 0) {
              return { metadata, content: extractedText(pdf.text, args.offset ?? 1) }
            }
            return {
              metadata,
              content: await inspect(
                `${args.question}${pdf.text ? `\n\nExtracted PDF text:\n${pdf.text}` : ""}`,
                pdf.images.map((image) => ({
                  filename: `page-${image.page}.png`,
                  mediaType: image.mimeType,
                  bytes: image.bytes,
                }))
              ),
            }
          }

          const mediaType = imageMediaTypes.get(extension)
          if (!mediaType) {
            throw new Error("unsupported format; use read or shell for text files and archives")
          }
          return {
            metadata,
            content: await inspect(args.question, [
              { filename: basename(path), mediaType, bytes: await readFile(path) },
            ]),
          }
        },
      })
    })
  },
} satisfies Plugin.Plugin
