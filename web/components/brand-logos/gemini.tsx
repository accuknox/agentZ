import { useId, type SVGProps } from "react"

export function Gemini(props: SVGProps<SVGSVGElement>) {
  const id = useId()
  return (
    <svg fill="none" viewBox="0 0 296 298" {...props}>
      <mask
        id={`${id}a`}
        width="296"
        height="298"
        x="0"
        y="0"
        maskUnits="userSpaceOnUse"
        style={{ maskType: "alpha" }}
      >
        <path
          fill="#3186FF"
          d="M141.2 4.9c2.3-6.2 11-6.1 13.2.1l6 17.4a184 184 0 0 0 111.2 113.1l19.3 6.9c6.2 2.3 6.2 11 .1 13.2l-19.4 7.1a184 184 0 0 0-109.5 109.4l-7.6 20.6c-2.2 6.1-10.8 6.1-13.1 0l-7.9-21.3a184 184 0 0 0-109-108.6l-19.7-7.3c-6.1-2.2-6.1-10.8-.1-13.1l20.1-7.5A184 184 0 0 0 133.3 26.3z"
        />
      </mask>
      <g mask={`url(#${id}a)`}>
        <g filter={`url(#${id}b)`}>
          <ellipse cx="163" cy="149" fill="#3689FF" rx="196" ry="159" />
        </g>
        <g filter={`url(#${id}c)`}>
          <ellipse cx="33.5" cy="142.5" fill="#F6C013" rx="68.5" ry="72.5" />
        </g>
        <g filter={`url(#${id}d)`}>
          <ellipse cx="19.5" cy="148.5" fill="#F6C013" rx="68.5" ry="72.5" />
        </g>
        <g filter={`url(#${id}e)`}>
          <path fill="#FA4340" d="M194 10.5C172 82.5 65.5 134.3 22.5 135L144-66z" />
        </g>
        <g filter={`url(#${id}f)`}>
          <path fill="#FA4340" d="M190.5-12.5C168.5 59.5 62 111.3 19 112L140.5-89z" />
        </g>
        <g filter={`url(#${id}g)`}>
          <path fill="#14BB69" d="M194.5 279.5C172.5 207.5 66 155.7 23 155l121.5 201z" />
        </g>
        <g filter={`url(#${id}h)`}>
          <path fill="#14BB69" d="M196.5 320.5C174.5 248.5 68 196.7 25 196l121.5 201z" />
        </g>
      </g>
      <defs>
        <filter
          id={`${id}b`}
          width="464"
          height="390"
          x="-69"
          y="-46"
          colorInterpolationFilters="sRGB"
          filterUnits="userSpaceOnUse"
        >
          <feFlood floodOpacity="0" result="BackgroundImageFix" />
          <feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape" />
          <feGaussianBlur result="effect1_foregroundBlur_69_17998" stdDeviation="18" />
        </filter>
        <filter
          id={`${id}c`}
          width="265"
          height="273"
          x="-99"
          y="6"
          colorInterpolationFilters="sRGB"
          filterUnits="userSpaceOnUse"
        >
          <feFlood floodOpacity="0" result="BackgroundImageFix" />
          <feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape" />
          <feGaussianBlur result="effect1_foregroundBlur_69_17998" stdDeviation="32" />
        </filter>
        <filter
          id={`${id}d`}
          width="265"
          height="273"
          x="-113"
          y="12"
          colorInterpolationFilters="sRGB"
          filterUnits="userSpaceOnUse"
        >
          <feFlood floodOpacity="0" result="BackgroundImageFix" />
          <feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape" />
          <feGaussianBlur result="effect1_foregroundBlur_69_17998" stdDeviation="32" />
        </filter>
        <filter
          id={`${id}e`}
          width="299.5"
          height="329"
          x="-41.5"
          y="-130"
          colorInterpolationFilters="sRGB"
          filterUnits="userSpaceOnUse"
        >
          <feFlood floodOpacity="0" result="BackgroundImageFix" />
          <feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape" />
          <feGaussianBlur result="effect1_foregroundBlur_69_17998" stdDeviation="32" />
        </filter>
        <filter
          id={`${id}f`}
          width="299.5"
          height="329"
          x="-45"
          y="-153"
          colorInterpolationFilters="sRGB"
          filterUnits="userSpaceOnUse"
        >
          <feFlood floodOpacity="0" result="BackgroundImageFix" />
          <feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape" />
          <feGaussianBlur result="effect1_foregroundBlur_69_17998" stdDeviation="32" />
        </filter>
        <filter
          id={`${id}g`}
          width="299.5"
          height="329"
          x="-41"
          y="91"
          colorInterpolationFilters="sRGB"
          filterUnits="userSpaceOnUse"
        >
          <feFlood floodOpacity="0" result="BackgroundImageFix" />
          <feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape" />
          <feGaussianBlur result="effect1_foregroundBlur_69_17998" stdDeviation="32" />
        </filter>
        <filter
          id={`${id}h`}
          width="299.5"
          height="329"
          x="-39"
          y="132"
          colorInterpolationFilters="sRGB"
          filterUnits="userSpaceOnUse"
        >
          <feFlood floodOpacity="0" result="BackgroundImageFix" />
          <feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape" />
          <feGaussianBlur result="effect1_foregroundBlur_69_17998" stdDeviation="32" />
        </filter>
      </defs>
    </svg>
  )
}
