import type { Metadata } from "next"
import { Archivo } from "next/font/google"
import localFont from "next/font/local"
import { connection } from "next/server"
import { Suspense } from "react"
import { getEnv } from "@/lib/env"
import "./globals.css"
import Providers, { RequestStateHydrator } from "@/components/providers"
import { getCurrentUserPreferences } from "@/data/user-preferences"
import { getAuthSession } from "@/lib/auth"

const archivo = Archivo({
  axes: ["wdth"],
  subsets: ["latin"],
  style: ["normal", "italic"],
  variable: "--font-archivo",
})
const iosevka = localFont({
  src: [
    { path: "./fonts/iosevka-latin-400-normal.woff2", weight: "400", style: "normal" },
    { path: "./fonts/iosevka-latin-500-normal.woff2", weight: "500", style: "normal" },
    { path: "./fonts/iosevka-latin-600-normal.woff2", weight: "600", style: "normal" },
    { path: "./fonts/iosevka-latin-700-normal.woff2", weight: "700", style: "normal" },
  ],
  display: "swap",
  // Root-layout preloads apply to every route, but most first paints have no monospace text.
  preload: false,
  // The default Arial-metric fallback is proportional, so let the CSS monospace stack cover loading.
  adjustFontFallback: false,
  variable: "--font-iosevka",
})
const socialTitle = "AgentZ | By Team AccuKnox"
const description =
  "Zero-trust agentic AI platform. Build, run, and govern AI agents. Secure by design."
const socialImage = {
  url: "/agentz-social-card.png",
  alt: "AgentZ by Team AccuKnox",
  width: 1200,
  height: 630,
}

export async function generateMetadata(): Promise<Metadata> {
  // The public origin is deployment-specific and must stay out of the image.
  await connection()

  return {
    metadataBase: new URL(getEnv().BETTER_AUTH_URL),
    title: {
      default: "AgentZ",
      template: "%s | AgentZ",
    },
    description,
    icons: ["/agentz-logo.svg"],
    openGraph: {
      title: socialTitle,
      description,
      images: [socialImage],
      siteName: "AgentZ",
      type: "website",
    },
    twitter: {
      card: "summary_large_image",
      title: socialTitle,
      description,
      images: [socialImage],
    },
  }
}

const sidebarPrePaintScript =
  'if(/(?:^|; )sidebar_state=false(?:;|$)/.test(document.cookie))document.documentElement.dataset.sidebar="collapsed"'

export default function RootLayout({ children }: Readonly<{ children: React.ReactNode }>) {
  // The shell can paint before RequestStateHydrator receives the saved preference.
  return (
    <html
      lang="en"
      data-hide-scrollbars=""
      className={`h-full font-sans antialiased ${archivo.variable} ${iosevka.variable}`}
      suppressHydrationWarning
    >
      <body className="min-h-svh bg-background text-foreground">
        <script dangerouslySetInnerHTML={{ __html: sidebarPrePaintScript }} />
        <a
          className="fixed top-2 left-2 z-50 -translate-y-16 rounded-md bg-background px-3 py-2 text-sm font-medium text-foreground shadow-sm transition-transform focus-visible:translate-y-0 focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background focus-visible:outline-none"
          href="#main-content"
        >
          Skip to content
        </a>
        <Providers
          requestStateSync={
            <Suspense fallback={null}>
              <RequestStateSync />
            </Suspense>
          }
        >
          {children}
        </Providers>
      </body>
    </html>
  )
}

async function RequestStateSync() {
  await connection()
  const [preferences, authSession] = await Promise.all([
    getCurrentUserPreferences({ required: false }),
    getAuthSession(),
  ])
  const session = authSession && {
    user: authSession.session.user,
    session: { ...authSession.session.session, token: "" },
  }

  return (
    <RequestStateHydrator
      session={session ?? null}
      hideAllScrollbars={preferences.hideAllScrollbars}
    />
  )
}
