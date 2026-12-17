<div align="center">
    <img src=".github/assets/agentz-logo-horizontal.png" alt="AgentZ" width="360">
    <h3>Zero Trust Agentic AI Platform</h3>
    <p><b>Build, run, and govern AI agents. Secure by design.</b></p>
    <p>
        Every agent runs inside a default-deny sandbox and never receives a
        credential.<br/>
        Every agent action is traceable.
    </p>
    <a href="https://www.producthunt.com/products/agentz?embed=true&utm_source=badge-featured&utm_medium=badge&utm_campaign=badge-agentz" target="_blank" rel="noopener noreferrer"><img alt="AgentZ - Zero Trust Platform to Build, Run Govern AI Agents | Product Hunt" width="250" height="54" src="https://api.producthunt.com/widgets/embed-image/v1/featured.svg?post_id=1216150&theme=light&t=1787120477230"></a>
    <br/><br/>
</div>

AgentZ is a multi-tenant platform for running AI agents. It provides strong isolation guarantees,
zero credential exposure to agents, default-deny network posture and control over the software
packages your agents have access to.

**[Website](https://accuknox.com/platform/agentz/)**: the AgentZ landing page.
**[DeepWiki](https://deepwiki.com/accuknox/agentZ)**: chat with the repo and contribute fast.

![](./.github/assets/organisation.png)

## Building Blocks

![](./.github/assets/building-blocks.png)

1. **Inference Providers**. The [OpenCode](https://opencode.ai/) catalog includes Amazon Bedrock,
   GCP Vertex, and Azure AI Foundry. AgentZ also supports Codex subscriptions and custom OpenAI- and
   Anthropic-compatible endpoints. Enable `allowClaudeSubscription` on the tenant to use a Claude
   subscription with external Claude Code and Claude Desktop agents.

2. **Skills**: There are two kinds of skills: mutable and immutable. Mutable skills are those that
   can be modified by the agents, and in fact, are often produced by the agents themselves.
   Immutable skills are uploaded by users and support versioning and rollbacks.

3. **MCP tools**: Similar to inference providers, we also provide a catalog for MCP servers. If
   there's a provider we do not support, you can add a custom server.

4. **Sandbox**: A set of reusable configuration (models, skills, mcp tools, software packages and
   allowed hosts). Agents inherit all the properties of their sandbox. You can swap or reconfigure
   an agent's sandbox at any time, and the agent's properties change with it.

5. **Agents**: An agent is a Kubernetes Pod that runs an OpenCode server with custom plugins and
   tools under the hood. AgentZ uses Cilium network policies to implement a default-deny posture. An
   agent pod cannot send traffic to any destination unless an explicit rule permits it.

   Agents are stateful and must be treated as such. A Kubernetes PVC backs their home directory, so
   it persists across restarts.

6. **Secrets**: MCP is not without its problems. Often, using a CLI tool is simpler and more
   effective. CLI tools that connect to external services, such as Gmail and Google Calendar,
   require authentication tokens or API keys. This is where the secret injection proxy comes into
   play.

   When you create a secret in AgentZ, instead of injecting the actual credential, we inject a
   placeholder, such as `agentz:resolve:env:API_KEY`. When your agents call Gmail APIs, the
   injection proxy replaces the placeholder with the actual credential. Your agents never get direct
   access to the credential.

   Furthermore, when creating a secret, you must explicitly provide a set of hosts for which the
   secret is valid. This helps prevent secret exfiltration.

![](./.github/assets/secret-injection.png)

## Workflows

- You can ask your agents to develop workflows for repeated tasks
- Workflows can run on a schedule or can be invoked through a webhook. Check
  [#40](https://github.com/accuknox/agentZ/pull/40).
- Workflow supports typed fields and arbitrary JSON (check
  [#48](https://github.com/accuknox/agentZ/pull/48)) as inputs.

## OpenCode Interoperability

There are dozens of AI agents out there. We did not want to reinvent our own. We believe
meta-harness is the right way to go.

For OpenCode v2 Desktop and CLI, use `https://<host>/api/opencode/<agent>` as the server URL
and an OpenCode API key for that Agent as the password.

```
export OPENCODE_PASSWORD={API_KEY}
opencode --server https://agentzharness.ai/api/opencode/{AGENT_NAME}
opencode run --server https://agentzharness.ai/api/opencode/{AGENT_NAME} "Summarize the open tasks"
```

The mobile app drops the path from the server URL, so it needs a
[dedicated OpenCode hostname](docs/self-hosting-guide/README.md#install-agentz). Use the Agent's
name as the username and the API key as the password.

Conversations run in the agent's home directory, whatever directory you start the client in.

## Open-Source Projects

This project wouldn't have been possible without the many excellent open-source libraries and
projects it builds on.

- [OpenCode](http://opencode.ai/)
- [AgentGateway](https://agentgateway.dev/)
- [OpenBao](https://openbao.org/)
- [Cilium](https://cilium.io/)
- [KubeArmor](https://kubearmor.io/)
- [Better Auth](https://better-auth.com/)
