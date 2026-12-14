"use client"

import { oauthProviderClient } from "@better-auth/oauth-provider/client"
import { createAuthClient } from "better-auth/react"
import { twoFactorClient } from "better-auth/client/plugins"

export const authClient = createAuthClient({
  // Every server render and gateway call verifies the session, and sign-out
  // still broadcasts across tabs, so focus refetches only add database reads.
  sessionOptions: { refetchOnWindowFocus: false },
  plugins: [
    twoFactorClient({
      onTwoFactorRedirect() {
        const target = new URL("/signin/two-factor", window.location.href)
        target.search = window.location.search
        window.location.replace(target.href)
      },
    }),
    oauthProviderClient(),
  ],
})
