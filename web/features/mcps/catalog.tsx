import {
  Adobe,
  Ahrefs,
  Asana,
  Atlassian,
  Calendly,
  Canva,
  ClickUp,
  Cloudinary,
  Dropbox,
  Figma,
  Gmail,
  GoogleCalendar,
  GoogleDrive,
  Granola,
  HuggingFace,
  Linear,
  Microsoft,
  Netlify,
  Notion,
  PDF,
  PayPal,
  PlanetScale,
  PostHog,
  Postman,
  Sanity,
  Sentry,
  Slack,
  Stripe,
  Supabase,
  Threejs,
  Udemy,
  Vercel,
  Webflow,
  WordPress,
  Zoom,
} from "./mcp-logos"
import { Cloudflare } from "@/components/brand-logos/cloudflare"
import { GoogleCloud } from "@/components/brand-logos/google-cloud"
import { GitHubIcon } from "@/components/brand-icons"
import { Cable } from "lucide-react"
import type { SVGProps } from "react"

export type McpServer = {
  name: string
  mcpUrl: string
  icon: React.ComponentType<SVGProps<SVGSVGElement>>
}

export const mcpServers = [
  {
    name: "AdisInsight",
    mcpUrl: "https://adisinsight-mcp.springer.com/mcp",
    icon: Cable,
  },
  {
    name: "Adobe Experience Manager",
    mcpUrl: "https://mcp.adobeaemcloud.com/adobe/mcp/aem",
    icon: Adobe,
  },
  {
    name: "Adobe Marketing Agent",
    mcpUrl: "https://aep-ai-ama.adobe.io/mcp",
    icon: Adobe,
  },
  {
    name: "Ahrefs",
    mcpUrl: "https://api.ahrefs.com/mcp/mcp",
    icon: Ahrefs,
  },
  {
    name: "AirOps",
    mcpUrl: "https://app.airops.com/mcp",
    icon: Cable,
  },
  {
    name: "Airtable",
    mcpUrl: "https://mcp.airtable.com/mcp",
    icon: Cable,
  },
  {
    name: "Airwallex Developer",
    mcpUrl: "https://mcp-demo.airwallex.com/developer",
    icon: Cable,
  },
  {
    name: "Amplitude",
    mcpUrl: "https://mcp.amplitude.com/mcp",
    icon: Cable,
  },
  {
    name: "Apollo.io",
    mcpUrl: "https://mcp.apollo.io/mcp",
    icon: Cable,
  },
  {
    name: "Asana",
    mcpUrl: "https://mcp.asana.com/v2/mcp",
    icon: Asana,
  },
  {
    name: "Atlassian Rovo",
    mcpUrl: "https://mcp.atlassian.com/v1/mcp/authv2",
    icon: Atlassian,
  },
  {
    name: "Attio",
    mcpUrl: "https://mcp.attio.com/mcp",
    icon: Cable,
  },
  {
    name: "Aura",
    mcpUrl: "https://mcp.auraintelligence.com/mcp",
    icon: Cable,
  },
  {
    name: "AWS Marketplace",
    mcpUrl: "https://marketplace-mcp.us-east-1.api.aws/mcp",
    icon: Cable,
  },
  {
    name: "Base44",
    mcpUrl: "https://app.base44.com/mcp",
    icon: Cable,
  },
  {
    name: "Bigdata.com",
    mcpUrl: "https://mcp.bigdata.com/",
    icon: Cable,
  },
  {
    name: "BioRender",
    mcpUrl: "https://mcp.services.biorender.com/mcp",
    icon: Cable,
  },
  {
    name: "Bitly",
    mcpUrl: "https://api-ssl.bitly.com/v4/mcp",
    icon: Cable,
  },
  {
    name: "Box",
    mcpUrl: "https://mcp.box.com",
    icon: Cable,
  },
  {
    name: "Brex",
    mcpUrl: "https://api.brex.com/mcp",
    icon: Cable,
  },
  {
    name: "Calendly",
    mcpUrl: "https://mcp.calendly.com",
    icon: Calendly,
  },
  {
    name: "Candid",
    mcpUrl: "https://mcp.candid.org/mcp",
    icon: Cable,
  },
  {
    name: "Canva",
    mcpUrl: "https://mcp.canva.com/mcp",
    icon: Canva,
  },
  {
    name: "CB Insights",
    mcpUrl: "https://mcp.cbinsights.com",
    icon: Cable,
  },
  {
    name: "CData Connect AI",
    mcpUrl: "https://mcp.cloud.cdata.com/mcp",
    icon: Cable,
  },
  {
    name: "Chronograph",
    mcpUrl: "https://ai.chronograph.pe/mcp",
    icon: Cable,
  },
  {
    name: "Circleback",
    mcpUrl: "https://app.circleback.ai/api/mcp",
    icon: Cable,
  },
  {
    name: "Clarify",
    mcpUrl: "https://api.clarify.ai/mcp",
    icon: Cable,
  },
  {
    name: "Clay",
    mcpUrl: "https://api.clay.com/v3/mcp",
    icon: Cable,
  },
  {
    name: "ClickUp",
    mcpUrl: "https://mcp.clickup.com/mcp",
    icon: ClickUp,
  },
  {
    name: "Close",
    mcpUrl: "https://mcp.close.com/mcp",
    icon: Cable,
  },
  {
    name: "Cloudflare Developer Platform",
    mcpUrl: "https://bindings.mcp.cloudflare.com/mcp",
    icon: Cloudflare,
  },
  {
    name: "Cloudinary",
    mcpUrl: "https://asset-management.mcp.cloudinary.com/sse",
    icon: Cloudinary,
  },
  {
    name: "Common Room",
    mcpUrl: "https://mcp.commonroom.io/mcp",
    icon: Cable,
  },
  {
    name: "Consensus",
    mcpUrl: "https://mcp.consensus.app/mcp",
    icon: Cable,
  },
  {
    name: "Contentsquare",
    mcpUrl: "https://api.contentsquare.com/mcp",
    icon: Cable,
  },
  {
    name: "Context7",
    mcpUrl: "https://mcp.context7.com/mcp",
    icon: Cable,
  },
  {
    name: "Composio",
    mcpUrl: "https://connect.composio.dev/mcp",
    icon: Cable,
  },
  {
    name: "Coupler.io",
    mcpUrl: "https://mcp.coupler.io/mcp/",
    icon: Cable,
  },
  {
    name: "Craft",
    mcpUrl: "https://mcp.craft.do/my/mcp",
    icon: Cable,
  },
  {
    name: "Crossbeam",
    mcpUrl: "https://mcp.crossbeam.com",
    icon: Cable,
  },
  {
    name: "Daloopa",
    mcpUrl: "https://mcp.daloopa.com/server/mcp",
    icon: Cable,
  },
  {
    name: "DevRev",
    mcpUrl: "https://api.devrev.ai/mcp/v1",
    icon: Cable,
  },
  {
    name: "Digits",
    mcpUrl: "https://api.digits.com/mcp",
    icon: Cable,
  },
  {
    name: "DocuSeal",
    mcpUrl: "https://docuseal.com/mcp",
    icon: Cable,
  },
  {
    name: "DocuSign",
    mcpUrl: "https://mcp.docusign.com/mcp",
    icon: Cable,
  },
  {
    name: "Dovetail",
    mcpUrl: "https://dovetail.com/api/mcp",
    icon: Cable,
  },
  {
    name: "Dropbox",
    mcpUrl: "https://mcp.dropbox.com/mcp",
    icon: Dropbox,
  },
  {
    name: "Egnyte",
    mcpUrl: "https://mcp-server.egnyte.com/mcp",
    icon: Cable,
  },
  {
    name: "Enterpret Wisdom",
    mcpUrl: "https://wisdom-api.enterpret.com/server/mcp",
    icon: Cable,
  },
  {
    name: "Exa",
    mcpUrl: "https://mcp.exa.ai/mcp",
    icon: Cable,
  },
  {
    name: "FactSet AI-Ready Data",
    mcpUrl: "https://mcp.factset.com/content/v1",
    icon: Cable,
  },
  {
    name: "Fathom",
    mcpUrl: "https://api.fathom.ai/mcp",
    icon: Cable,
  },
  {
    name: "Fellow.ai",
    mcpUrl: "https://fellow.app/mcp",
    icon: Cable,
  },
  {
    name: "Fever Event Discovery",
    mcpUrl: "https://data-search.apigw.feverup.com/mcp",
    icon: Cable,
  },
  {
    name: "Figma",
    mcpUrl: "https://mcp.figma.com/mcp",
    icon: Figma,
  },
  {
    name: "Fireflies",
    mcpUrl: "https://api.fireflies.ai/mcp",
    icon: Cable,
  },
  {
    name: "Fiscal.ai",
    mcpUrl: "https://api.fiscal.ai/mcp/sse",
    icon: Cable,
  },
  {
    name: "G2",
    mcpUrl: "https://mcp.g2.com/mcp",
    icon: Cable,
  },
  {
    name: "Gainsight Staircase AI",
    mcpUrl: "https://mcp.staircase.ai/mcp",
    icon: Cable,
  },
  {
    name: "Gamma",
    mcpUrl: "https://mcp.gamma.app/mcp",
    icon: Cable,
  },
  {
    name: "GitHub",
    mcpUrl: "https://api.githubcopilot.com/mcp/",
    icon: GitHubIcon,
  },
  {
    name: "Gmail",
    mcpUrl: "https://gmailmcp.googleapis.com/mcp/v1",
    icon: Gmail,
  },
  {
    name: "Google Calendar",
    mcpUrl: "https://calendarmcp.googleapis.com/mcp/v1",
    icon: GoogleCalendar,
  },
  {
    name: "Google Cloud BigQuery",
    mcpUrl: "https://bigquery.googleapis.com/mcp",
    icon: GoogleCloud,
  },
  {
    name: "Google Compute Engine",
    mcpUrl: "https://compute.googleapis.com/mcp",
    icon: GoogleCloud,
  },
  {
    name: "Google Drive",
    mcpUrl: "https://drivemcp.googleapis.com/mcp/v1",
    icon: GoogleDrive,
  },
  {
    name: "GovTribe",
    mcpUrl: "https://govtribe.com/mcp",
    icon: Cable,
  },
  {
    name: "Granola",
    mcpUrl: "https://mcp.granola.ai/mcp",
    icon: Granola,
  },
  {
    name: "Guru",
    mcpUrl: "https://mcp.api.getguru.com/mcp",
    icon: Cable,
  },
  {
    name: "Gusto",
    mcpUrl: "https://mcp.api.gusto.com/anthropic",
    icon: Cable,
  },
  {
    name: "Harmonic",
    mcpUrl: "https://mcp.api.harmonic.ai",
    icon: Cable,
  },
  {
    name: "Harvey",
    mcpUrl: "https://api.harvey.ai/hosted_mcp/mcp",
    icon: Cable,
  },
  {
    name: "Honeycomb",
    mcpUrl: "https://mcp.honeycomb.io/mcp",
    icon: Cable,
  },
  {
    name: "HubSpot",
    mcpUrl: "https://mcp.hubspot.com/anthropic",
    icon: Cable,
  },
  {
    name: "Hugging Face",
    mcpUrl: "https://huggingface.co/mcp?login&gradio=none",
    icon: HuggingFace,
  },
  {
    name: "incident.io",
    mcpUrl: "https://mcp.incident.io/mcp",
    icon: Cable,
  },
  {
    name: "Indeed",
    mcpUrl: "https://mcp.indeed.com/claude/mcp",
    icon: Cable,
  },
  {
    name: "Instacart",
    mcpUrl: "https://fig-mcp.instacart.com/mcp",
    icon: Cable,
  },
  {
    name: "Intercom",
    mcpUrl: "https://mcp.intercom.com/mcp",
    icon: Cable,
  },
  {
    name: "Intuit Credit Karma",
    mcpUrl: "https://anthropic.mcp.creditkarma.com/mcp",
    icon: Cable,
  },
  {
    name: "Intuit Mailchimp",
    mcpUrl: "https://ai-inc.mailchimp.com/claude/mcp/v2",
    icon: Cable,
  },
  {
    name: "Intuit TurboTax",
    mcpUrl: "https://ai-inc.turbotax.intuit.com/358A1C1B-F73B-46A7-B130-4B14916E6843/v1/mcp",
    icon: Cable,
  },
  {
    name: "Jam",
    mcpUrl: "https://mcp.jam.dev/mcp",
    icon: Cable,
  },
  {
    name: "Jentic",
    mcpUrl: "https://api.jentic.com/mcp",
    icon: Cable,
  },
  {
    name: "Jotform",
    mcpUrl: "https://mcp.jotform.com/mcp-app",
    icon: Cable,
  },
  {
    name: "Ketryx",
    mcpUrl: "https://app.ketryx.com/api/mcp",
    icon: Cable,
  },
  {
    name: "Klaviyo",
    mcpUrl: "https://mcp.klaviyo.com/mcp?include-mcp-app=true",
    icon: Cable,
  },
  {
    name: "Krisp",
    mcpUrl: "https://mcp.krisp.ai/mcp",
    icon: Cable,
  },
  {
    name: "LegalZoom",
    mcpUrl: "https://www.legalzoom.com/mcp/claude/v1",
    icon: Cable,
  },
  {
    name: "LILT",
    mcpUrl: "https://mcp.lilt.com/mcp",
    icon: Cable,
  },
  {
    name: "Linear",
    mcpUrl: "https://mcp.linear.app/mcp",
    icon: Linear,
  },
  {
    name: "Local Falcon",
    mcpUrl: "https://mcp.localfalcon.com",
    icon: Cable,
  },
  {
    name: "Lorikeet",
    mcpUrl: "https://api.lorikeetcx.ai/v1/mcp",
    icon: Cable,
  },
  {
    name: "LSEG",
    mcpUrl: "https://api.analytics.lseg.com/lfa/mcp/server-cl",
    icon: Cable,
  },
  {
    name: "Lucid",
    mcpUrl: "https://mcp.lucid.app/mcp",
    icon: Cable,
  },
  {
    name: "Lumin",
    mcpUrl: "https://mcp.luminpdf.com/mcp",
    icon: Cable,
  },
  {
    name: "LunarCrush",
    mcpUrl: "https://lunarcrush.ai/mcp",
    icon: Cable,
  },
  {
    name: "Lusha",
    mcpUrl: "https://mcp.lusha.com/",
    icon: Cable,
  },
  {
    name: "Magic Patterns",
    mcpUrl: "https://mcp.magicpatterns.com/mcp",
    icon: Cable,
  },
  {
    name: "MailerLite",
    mcpUrl: "https://mcp.mailerlite.com/mcp",
    icon: Cable,
  },
  {
    name: "Make",
    mcpUrl: "https://mcp.make.com",
    icon: Cable,
  },
  {
    name: "Medidata",
    mcpUrl: "https://mcp.imedidata.com/mcp",
    icon: Cable,
  },
  {
    name: "Melon",
    mcpUrl: "https://mcp.melon.com/mcp/",
    icon: Cable,
  },
  {
    name: "Mem",
    mcpUrl: "https://mcp.mem.ai/mcp",
    icon: Cable,
  },
  {
    name: "Mercury",
    mcpUrl: "https://mcp.mercury.com/mcp",
    icon: Cable,
  },
  {
    name: "Metaview",
    mcpUrl: "https://mcp.metaview.ai/mcp",
    icon: Cable,
  },
  {
    name: "Microsoft 365",
    mcpUrl: "https://microsoft365.mcp.claude.com/mcp",
    icon: Microsoft,
  },
  {
    name: "Miro",
    mcpUrl: "https://mcp.miro.com/",
    icon: Cable,
  },
  {
    name: "Mixpanel",
    mcpUrl: "https://mcp.mixpanel.com/mcp",
    icon: Cable,
  },
  {
    name: "monday.com",
    mcpUrl: "https://mcp.monday.com/mcp",
    icon: Cable,
  },
  {
    name: "Moody's",
    mcpUrl: "https://api.moodys.com/genai-ready-data/m1/mcp",
    icon: Cable,
  },
  {
    name: "Morningstar",
    mcpUrl: "https://mcp.morningstar.com/mcp",
    icon: Cable,
  },
  {
    name: "MotherDuck",
    mcpUrl: "https://api.motherduck.com/mcp",
    icon: Cable,
  },
  {
    name: "MSCI",
    mcpUrl: "https://mcp.msci.com/mcp/v1.0/mcp",
    icon: Cable,
  },
  {
    name: "MT Newswires",
    mcpUrl: "https://vast-mcp.blueskyapi.com/mcp",
    icon: Cable,
  },
  {
    name: "Netlify",
    mcpUrl: "https://netlify-mcp.netlify.app/mcp",
    icon: Netlify,
  },
  {
    name: "Notion",
    mcpUrl: "https://mcp.notion.com/mcp",
    icon: Notion,
  },
  {
    name: "Omni Analytics",
    mcpUrl: "https://callbacks.omniapp.co/callback/mcp",
    icon: Cable,
  },
  {
    name: "Orion by Gravity",
    mcpUrl: "https://g.runorion.com/mcp",
    icon: Cable,
  },
  {
    name: "Outreach",
    mcpUrl: "https://api.outreach.io/mcp/",
    icon: Cable,
  },
  {
    name: "PagerDuty",
    mcpUrl: "https://mcp.pagerduty.com/mcp",
    icon: Cable,
  },
  {
    name: "PayPal",
    mcpUrl: "https://mcp.paypal.com/mcp",
    icon: PayPal,
  },
  {
    name: "PDF Viewer",
    mcpUrl: "https://example-server.modelcontextprotocol.io/pdf/mcp",
    icon: PDF,
  },
  {
    name: "PitchBook Premium",
    mcpUrl: "https://premium.mcp.pitchbook.com/mcp",
    icon: Cable,
  },
  {
    name: "Plaid Developer Tools",
    mcpUrl: "https://api.dashboard.plaid.com/mcp/sse",
    icon: Cable,
  },
  {
    name: "PlanetScale",
    mcpUrl: "https://mcp.pscale.dev/mcp/planetscale",
    icon: PlanetScale,
  },
  {
    name: "Play Sheet Music",
    mcpUrl: "https://example-server.modelcontextprotocol.io/sheet-music/mcp",
    icon: Cable,
  },
  {
    name: "PlayMCP",
    mcpUrl: "https://playmcp.kakao.com/mcp",
    icon: Cable,
  },
  {
    name: "PostHog",
    mcpUrl: "https://mcp.posthog.com/mcp",
    icon: PostHog,
  },
  {
    name: "Postman",
    mcpUrl: "https://mcp.postman.com/minimal",
    icon: Postman,
  },
  {
    name: "Process Street",
    mcpUrl: "https://mcp.process.st",
    icon: Cable,
  },
  {
    name: "Pylon",
    mcpUrl: "https://mcp.usepylon.com/",
    icon: Cable,
  },
  {
    name: "Quartr",
    mcpUrl: "https://mcp.quartr.com/mcp",
    icon: Cable,
  },
  {
    name: "Ramp",
    mcpUrl: "https://ramp-mcp-remote.ramp.com/mcp",
    icon: Cable,
  },
  {
    name: "Razorpay",
    mcpUrl: "https://mcp.razorpay.com/mcp",
    icon: Cable,
  },
  {
    name: "Resy",
    mcpUrl: "https://apigw.americanexpress.com/dining/v1/mcp",
    icon: Cable,
  },
  {
    name: "Rillet",
    mcpUrl: "https://api.rillet.com/mcp",
    icon: Cable,
  },
  {
    name: "S&P Global",
    mcpUrl: "https://kfinance.kensho.com/integrations/mcp",
    icon: Cable,
  },
  {
    name: "Sanity",
    mcpUrl: "https://mcp.sanity.io",
    icon: Sanity,
  },
  {
    name: "Scholar Gateway",
    mcpUrl: "https://connector.scholargateway.ai/mcp",
    icon: Cable,
  },
  {
    name: "Sentry",
    mcpUrl: "https://mcp.sentry.dev/mcp",
    icon: Sentry,
  },
  {
    name: "SignNow",
    mcpUrl: "https://mcp-server.signnow.com/mcp",
    icon: Cable,
  },
  {
    name: "Similarweb",
    mcpUrl: "https://mcp.similarweb.com",
    icon: Cable,
  },
  {
    name: "Slack",
    mcpUrl: "https://mcp.slack.com/mcp",
    icon: Slack,
  },
  {
    name: "Sprouts Data Intelligence",
    mcpUrl: "https://sprouts-mcp-server.kartikay-dhar.workers.dev",
    icon: Cable,
  },
  {
    name: "Square",
    mcpUrl: "https://mcp.squareup.com/sse",
    icon: Cable,
  },
  {
    name: "Stripe",
    mcpUrl: "https://mcp.stripe.com",
    icon: Stripe,
  },
  {
    name: "Stytch",
    mcpUrl: "https://mcp.stytch.dev/mcp",
    icon: Cable,
  },
  {
    name: "Supabase",
    mcpUrl: "https://mcp.supabase.com/mcp",
    icon: Supabase,
  },
  {
    name: "Superhuman Mail",
    mcpUrl: "https://mcp.mail.superhuman.com/mcp",
    icon: Cable,
  },
  {
    name: "Supermetrics Marketing Analytics",
    mcpUrl: "https://mcp.supermetrics.com/mcp",
    icon: Cable,
  },
  {
    name: "Sybill",
    mcpUrl: "https://mcp.sybill.ai/mcp",
    icon: Cable,
  },
  {
    name: "Synapse.org",
    mcpUrl: "https://mcp.synapse.org/mcp",
    icon: Cable,
  },
  {
    name: "Tango",
    mcpUrl: "https://govcon.dev/mcp",
    icon: Cable,
  },
  {
    name: "Tavily",
    mcpUrl: "https://mcp.tavily.com/mcp",
    icon: Cable,
  },
  {
    name: "Three.js 3D Viewer",
    mcpUrl: "https://example-server.modelcontextprotocol.io/threejs/mcp",
    icon: Threejs,
  },
  {
    name: "Ticket Tailor",
    mcpUrl: "https://mcp.tickettailor.ai/mcp",
    icon: Cable,
  },
  {
    name: "Tropic",
    mcpUrl: "https://app.tropicapp.io/mcp",
    icon: Cable,
  },
  {
    name: "Udemy Business",
    mcpUrl: "https://api.udemy.com/mcp",
    icon: Udemy,
  },
  {
    name: "Unthread",
    mcpUrl: "https://app.unthread.io/api/mcp",
    icon: Cable,
  },
  {
    name: "Vercel",
    mcpUrl: "https://mcp.vercel.com/",
    icon: Vercel,
  },
  {
    name: "Vibe Prospecting",
    mcpUrl: "https://vibeprospecting.explorium.ai/mcp",
    icon: Cable,
  },
  {
    name: "Webflow",
    mcpUrl: "https://mcp.webflow.com/mcp",
    icon: Webflow,
  },
  {
    name: "Windsor.ai",
    mcpUrl: "https://mcp.windsor.ai",
    icon: Cable,
  },
  {
    name: "Wix",
    mcpUrl: "https://mcp.wix.com/mcp",
    icon: Cable,
  },
  {
    name: "WordPress.com",
    mcpUrl: "https://public-api.wordpress.com/wpcom/v2/mcp/v1",
    icon: WordPress,
  },
  {
    name: "Zapier",
    mcpUrl: "https://mcp.zapier.com/api/v1/connect",
    icon: Cable,
  },
  {
    name: "Zocks",
    mcpUrl: "https://mcp.zocks.io/v1/mcp",
    icon: Cable,
  },
  {
    name: "Zoho Books",
    mcpUrl: "https://claude-zohobooks.zohomcp.com/mcp/message",
    icon: Cable,
  },
  {
    name: "Zoho CRM",
    mcpUrl: "https://claude-zohocrm.zohomcp.com/mcp/message",
    icon: Cable,
  },
  {
    name: "Zoho Desk",
    mcpUrl: "https://claude-zohodesk.zohomcp.com/mcp/message",
    icon: Cable,
  },
  {
    name: "Zoho Projects",
    mcpUrl: "https://claude-zohoprojects.zohomcp.com/mcp/message",
    icon: Cable,
  },
  {
    name: "Zoom",
    mcpUrl: "https://mcp.zoom.us/mcp/zoom/streamable",
    icon: Zoom,
  },
  {
    name: "ZoomInfo",
    mcpUrl: "https://mcp.zoominfo.com/mcp",
    icon: Cable,
  },
] as const satisfies readonly McpServer[]

export function findMcpServerByURL(mcpURL: string): McpServer | undefined {
  return mcpServers.find((server) => server.mcpUrl === mcpURL)
}

export function renderMcpServerIcon(mcpURL: string, props: SVGProps<SVGSVGElement>) {
  const Icon = findMcpServerByURL(mcpURL)?.icon ?? Cable
  return <Icon {...props} />
}

export function defaultMcpConnectionName(providerName: string): string {
  return providerName
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 32)
    .replace(/-+$/g, "")
}
