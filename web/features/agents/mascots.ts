import type { CSSProperties } from "react"
import type { AgentAppearance, MascotBreed, MascotColor } from "@/lib/gateway/client"

// The mascot family shares one contract across storage, controls and SVGs.
export const mascotNames = [
  "mochi",
  "ziglet",
  "slinky",
  "mallow",
  "pip",
  "pi",
] as const satisfies readonly MascotBreed[]
export const mascotColorNames = [
  "cream",
  "lilac",
  "peach",
  "rose",
  "coral",
  "amber",
  "lime",
  "mint",
  "sky",
  "slate",
] as const satisfies readonly MascotColor[]

export const defaultAgentAppearance: AgentAppearance = { breed: "mochi", color: "sky" }

export const mascots: Record<
  MascotBreed,
  {
    name: string
    path: string
    fold: string
    eyes: readonly [number, number, number, number]
    tilt: number
    period: number
  }
> = {
  mochi: {
    name: "Mochi",
    path: "M29 12C15 12 7 20 7 33S16 54 30 54L50 53 24 76C5 93 16 115 38 115L95 115C109 115 117 107 117 95S109 75 96 75L76 76 103 54C124 37 114 12 92 12Z",
    fold: "M50 53L77 52Q66 60 39 63ZM76 76L51 78Q63 69 88 66Z",
    eyes: [67, 33, 90, 32],
    tilt: -5,
    period: 1700,
  },
  ziglet: {
    name: "Ziglet",
    path: "M22 10Q7 10 7 24L7 52Q7 61 16 59L48 52 28 76Q21 84 32 83L51 80 36 113Q32 125 43 118L111 64Q122 55 108 56L81 59 112 24Q123 10 106 10Z",
    fold: "M48 52L71 47 39 63ZM51 80L72 77 46 91Z",
    eyes: [58, 30, 80, 27],
    tilt: 11,
    period: 1450,
  },
  slinky: {
    name: "Slinky",
    path: "M26 7L96 7C121 7 124 39 103 46L86 52C109 50 118 72 97 82L78 91L99 91C122 91 122 121 98 121L27 121C3 121 0 94 18 84L37 74C12 76 8 55 27 46L44 39L26 39C2 39 2 7 26 7Z",
    fold: "M44 39L73 39L27 46ZM86 52L48 55L103 46ZM37 74L72 71L18 84ZM78 91L51 91L97 82Z",
    eyes: [68, 23, 90, 23],
    tilt: 0,
    period: 1850,
  },
  mallow: {
    name: "Mallow",
    path: "M17 29C36 9 79 1 104 17C119 26 121 44 108 56C97 67 78 71 64 77C81 79 95 83 105 90C124 104 107 128 87 118C66 108 51 108 31 112C10 116 0 94 13 77C22 66 40 56 56 49C45 50 37 55 27 56C10 59 4 41 17 29Z",
    fold: "M56 49Q70 46 82 48Q62 49 37 59Q43 55 56 49ZM64 77Q55 76 43 78Q63 69 85 69Z",
    eyes: [66, 28, 88, 31],
    tilt: -12,
    period: 1950,
  },
  pip: {
    name: "Pip",
    path: "M28 22C15 27 9 38 13 50C17 62 29 66 43 60L47 58C15 94 33 119 62 119C89 119 110 107 103 89C99 79 89 76 77 80C92 66 109 54 109 36C109 7 70 4 28 22Z",
    fold: "M47 58L66 48Q54 60 39 68ZM77 80L64 86Q69 78 88 70Z",
    eyes: [51, 39, 73, 34],
    tilt: 8,
    period: 1750,
  },
  pi: {
    name: "Pi",
    path: "M9 34C17 16 31 12 55 12L97 12C119 12 124 43 101 49L93 50Q89 76 109 89C129 107 106 131 86 117Q59 99 62 53L54 53L40 106C33 131 0 121 7 97L21 53C9 55 4 44 9 34Z",
    fold: "M21 53L54 53 17 65ZM62 53L93 50 62 63Z",
    eyes: [40, 32, 63, 32],
    tilt: 4,
    period: 1900,
  },
}

export const mascotColors: Record<
  MascotColor,
  {
    name: string
    style: CSSProperties & Record<"--mascot-light" | "--mascot-dark", string>
  }
> = {
  cream: { name: "Cream", style: { "--mascot-light": "#ce9f61", "--mascot-dark": "#f7dcae" } },
  lilac: { name: "Lilac", style: { "--mascot-light": "#9470eb", "--mascot-dark": "#b79aff" } },
  peach: { name: "Peach", style: { "--mascot-light": "#fa9462", "--mascot-dark": "#ffac81" } },
  rose: { name: "Rose", style: { "--mascot-light": "#ec6399", "--mascot-dark": "#ff91bd" } },
  coral: { name: "Coral", style: { "--mascot-light": "#f26555", "--mascot-dark": "#ff8778" } },
  amber: { name: "Amber", style: { "--mascot-light": "#edaa22", "--mascot-dark": "#ffc44b" } },
  lime: { name: "Lime", style: { "--mascot-light": "#88ba32", "--mascot-dark": "#b1db58" } },
  mint: { name: "Mint", style: { "--mascot-light": "#32b68f", "--mascot-dark": "#5bd8ae" } },
  sky: { name: "Sky", style: { "--mascot-light": "#449ae9", "--mascot-dark": "#74beff" } },
  slate: { name: "Slate", style: { "--mascot-light": "#7c8da7", "--mascot-dark": "#afbfd6" } },
}
