import type { ExternalAgent } from "@/data/external-agents"
export const agentKinds = {
  codex: "Codex CLI",
  "chatgpt-desktop": "ChatGPT desktop",
  claude: "Claude Code",
  "claude-desktop": "Claude desktop",
  "github-copilot-cli": "GitHub copilot CLI",
  "github-copilot-desktop": "GitHub copilot desktop",
  "microsoft-copilot-studio": "Microsoft Copilot Studio",
} satisfies Record<ExternalAgent["kind"], string>
