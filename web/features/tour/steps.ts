const resourceSteps = [
  [
    "skills",
    "Import/Export skills",
    "Skills are folders that include instructions, scripts, and resources that your agents can load when needed.",
  ],
  ["mcps", "Connect your tools", "Add MCP connections so agents can use your tools and services."],
  [
    "sandboxes",
    "Set up sandboxes",
    "Choose the software and tools available to your agents and control their network access.",
  ],
  ["inference", "Choose AI models", "Add providers to give your agents access to AI models."],
] as const

export const workspaceSteps = [
  ["workspace", "Switch workspaces", "Move between your team's workspaces."],
  ["new-chat", "Start a chat", "Pick an agent and ask it to help with a task."],
  ["search-chats", "Find a chat", "Search past chats and pick up where you left off."],
  [
    "lens",
    "See what agents did",
    "Review agent actions, tool calls, and network or process activity.",
  ],
  [
    "workflows",
    "View workflows",
    "See each step in a workflow your agent created and how the steps connect.",
  ],
  ["triggers", "Set up triggers", "Run workflows on a schedule or through a webhook."],
  [
    "dashboards",
    "View dashboards",
    "Open dashboards your agents created to view data and reports.",
  ],
  ["agents", "Choose an agent", "Browse the agents in this workspace and see what each can do."],
  [
    "workspace-settings",
    "Configure your workspace",
    "Open Workspace settings for sandboxes, skills, MCP connections, inference, secrets, roles, and the event trail.",
  ],
] as const

export const workspaceSettingsSteps = [
  ...resourceSteps,
  [
    "secrets",
    "Add credentials",
    "Add API keys and passwords for your services. Agents use these credentials without seeing their values.",
  ],
  ["roles", "Manage access", "Control who can use and manage resources in this workspace."],
  ["event-trail", "Review changes", "See who made changes in this workspace and when."],
] as const

export const organizationSteps = [
  ["workspace", "Switch views", "Move between your team's workspaces."],
  [
    "workspaces",
    "Workspaces",
    "Browse your organization's workspaces and open one to get started.",
  ],
  ["users", "Users", "Manage who belongs to your organization and their access."],
  ["teams", "Teams", "Group people into teams to manage access together."],
  ["roles", "Roles", "Define what users and teams can access and manage."],
  ...resourceSteps.map(
    ([id, title, description]) =>
      [
        id,
        title,
        `${description} You can configure workspaces to inherit these resources.`,
      ] as const
  ),
  [
    "social-admission",
    "Control who can join",
    "Choose who can join your organization through Google or GitHub.",
  ],
  ["event-trail", "Review changes", "See who made changes in your organization and when."],
  ["general", "Organization details", "Update your organization's name and logo."],
] as const
