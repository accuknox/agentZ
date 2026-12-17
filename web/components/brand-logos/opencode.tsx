import type { SVGProps } from "react"

export function OpenCode(props: SVGProps<SVGSVGElement>) {
  return (
    <svg fill="none" viewBox="96 96 320 320" {...props}>
      <path d="M320 224V352H192V224H320Z" fill="currentColor" opacity={0.4} />
      <path
        d="M384 416H128V96H384V416ZM320 160H192V352H320V160Z"
        fill="currentColor"
        fillRule="evenodd"
        clipRule="evenodd"
      />
    </svg>
  )
}
