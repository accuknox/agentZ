import { useId, type SVGProps } from "react"

export function MicrosoftCopilot(props: SVGProps<SVGSVGElement>) {
  const id = useId()
  return (
    <svg fill="none" viewBox="2 4 43.998 40" {...props}>
      <path
        fill={`url(#${id}a)`}
        d="M34.14 7.33A4.63 4.63 0 0 0 29.7 4h-1.35a4.63 4.63 0 0 0-4.55 3.79L21.48 20.41l.57-1.97a4.63 4.63 0 0 1 4.45-3.33h7.85l3.3 1.28 3.17-1.28h-.93a4.63 4.63 0 0 1-4.44-3.32z"
      />
      <path
        fill={`url(#${id}b)`}
        d="M14.33 40.66A4.63 4.63 0 0 0 18.78 44h2.87a4.63 4.63 0 0 0 4.63-4.51l.31-12.16-.65 2.23a4.63 4.63 0 0 1-4.45 3.33h-7.92l-2.82-1.53-3.06 1.53h.92a4.63 4.63 0 0 1 4.44 3.34l1.28 4.43z"
      />
      <path
        fill={`url(#${id}c)`}
        d="M29.5 4H13.46c-4.58 0-7.33 6.06-9.16 12.11C2.12 23.29-.72 32.88 7.5 32.88h6.93a4.63 4.63 0 0 0 4.45-3.35 2079 2079 0 0 1 4.98-17.16c.84-2.84 1.54-5.28 2.62-6.8C27.08 4.71 28.09 4 29.5 4"
      />
      <path
        fill={`url(#${id}d)`}
        d="M29.5 4H13.46c-4.58 0-7.33 6.06-9.16 12.11C2.12 23.29-.72 32.88 7.5 32.88h6.93a4.63 4.63 0 0 0 4.45-3.35 2079 2079 0 0 1 4.98-17.16c.84-2.84 1.54-5.28 2.62-6.8C27.08 4.71 28.09 4 29.5 4"
      />
      <path
        fill={`url(#${id}e)`}
        d="M18.5 44h16.04c4.58 0 7.33-6.06 9.16-12.12 2.17-7.17 5.02-16.77-3.21-16.77h-6.92a4.63 4.63 0 0 0-4.46 3.36 2084 2084 0 0 1-4.97 17.16c-.84 2.84-1.54 5.28-2.62 6.8-.6.86-1.61 1.57-3.02 1.57"
      />
      <path
        fill={`url(#${id}f)`}
        d="M18.5 44h16.04c4.58 0 7.33-6.06 9.16-12.12 2.17-7.17 5.02-16.77-3.21-16.77h-6.92a4.63 4.63 0 0 0-4.46 3.36 2084 2084 0 0 1-4.97 17.16c-.84 2.84-1.54 5.28-2.62 6.8-.6.86-1.61 1.57-3.02 1.57"
      />
      <defs>
        <radialGradient
          id={`${id}a`}
          cx="0"
          cy="0"
          r="1"
          gradientTransform="matrix(-10.96051 -13.38922 12.59013 -10.30637 38.005 20.514)"
          gradientUnits="userSpaceOnUse"
        >
          <stop offset="0.096" stopColor="#00AEFF" />
          <stop offset="0.773" stopColor="#2253CE" />
          <stop offset="1" stopColor="#0736C4" />
        </radialGradient>
        <radialGradient
          id={`${id}b`}
          cx="0"
          cy="0"
          r="1"
          gradientTransform="rotate(51.84 -28.201 27.85)scale(15.9912 15.5119)"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#FFB657" />
          <stop offset="0.634" stopColor="#FF5F3D" />
          <stop offset="0.923" stopColor="#C02B3C" />
        </radialGradient>
        <radialGradient
          id={`${id}e`}
          cx="0"
          cy="0"
          r="1"
          gradientTransform="rotate(109.274 16.301 20.802)scale(38.3873 45.9867)"
          gradientUnits="userSpaceOnUse"
        >
          <stop offset="0.066" stopColor="#8C48FF" />
          <stop offset="0.5" stopColor="#F2598A" />
          <stop offset="0.896" stopColor="#FFB152" />
        </radialGradient>
        <linearGradient
          id={`${id}c`}
          x1="12.5"
          x2="14.788"
          y1="7.5"
          y2="33.975"
          gradientUnits="userSpaceOnUse"
        >
          <stop offset="0.156" stopColor="#0D91E1" />
          <stop offset="0.487" stopColor="#52B471" />
          <stop offset="0.652" stopColor="#98BD42" />
          <stop offset="0.937" stopColor="#FFC800" />
        </linearGradient>
        <linearGradient
          id={`${id}d`}
          x1="14.5"
          x2="15.75"
          y1="4"
          y2="32.885"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#3DCBFF" />
          <stop offset="0.247" stopColor="#0588F7" stopOpacity="0" />
        </linearGradient>
        <linearGradient
          id={`${id}f`}
          x1="42.586"
          x2="42.569"
          y1="13.346"
          y2="21.215"
          gradientUnits="userSpaceOnUse"
        >
          <stop offset="0.058" stopColor="#F8ADFA" />
          <stop offset="0.708" stopColor="#A86EDD" stopOpacity="0" />
        </linearGradient>
      </defs>
    </svg>
  )
}
