const retrySignInMessage = "Sign-in could not be completed. Try again."
const restartSignInMessage = "The sign-in session expired or was opened in another tab. Try again."

export const authErrorMessages = {
  access_denied: "Sign-in was cancelled or denied by the provider.",
  account_already_linked_to_different_user:
    "This sign-in method is already linked to another account.",
  account_not_linked:
    "An account already exists for this email. Sign in with the method you used before.",
  "email_doesn't_match": "The provider email does not match your account.",
  email_not_found:
    "The provider did not return an email address. Try another account or sign-in method.",
  email_password_auth_not_allowed: "Email/password sign-up is not allowed for this email address.",
  internal_server_error: retrySignInMessage,
  invalid_callback_request: retrySignInMessage,
  invalid_code: retrySignInMessage,
  invalid_email_or_password: "Invalid email or password.",
  no_callback_url: "Sign-in was started incorrectly. Retry from the sign-in page.",
  no_code: retrySignInMessage,
  oauth_provider_not_found: "This sign-in method is not available. Try another method.",
  session_expired: "Your session expired. Sign in again to continue.",
  social_admission_unavailable: retrySignInMessage,
  signup_disabled: "No account exists for this sign-in. Sign up first.",
  state_invalid: restartSignInMessage,
  state_mismatch: restartSignInMessage,
  state_not_found: restartSignInMessage,
  unable_to_create_session: retrySignInMessage,
  unable_to_create_user: retrySignInMessage,
  unable_to_get_user_info: "Sign-in failed or this account is not authorized for this application.",
  unable_to_link_account: retrySignInMessage,
  unknown: retrySignInMessage,
  user_exists: "Email is already in use.",
} as const

export type AuthError = keyof typeof authErrorMessages
export type SocialProvider = "github" | "google"
export type AuthPath = "/signin" | "/signup"
