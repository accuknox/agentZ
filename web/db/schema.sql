CREATE TYPE "public"."agent_share_capability" AS ENUM('share_non_authored', 'use_shared', 'read_shared_secret', 'write_shared_secret', 'delete_shared_secret');
CREATE TYPE "public"."api_key_target_type" AS ENUM('agent', 'workflow');
CREATE TYPE "public"."destructive_operation" AS ENUM('membership_disable', 'membership_remove', 'team_delete', 'role_reduce', 'access_revoke', 'workspace_delete');
CREATE TYPE "public"."destructive_target" AS ENUM('organization_membership', 'team', 'role', 'workspace_access', 'workspace');
CREATE TYPE "public"."event_trail_actor" AS ENUM('user', 'api_key', 'system');
CREATE TYPE "public"."event_trail_result" AS ENUM('succeeded', 'denied', 'failed');
CREATE TYPE "public"."event_trail_target" AS ENUM('organization', 'organization_membership', 'team', 'mcp_connection', 'inference_provider', 'inference_pool', 'role', 'sandbox', 'skill', 'agent', 'api_key', 'workspace_access', 'workspace', 'guardrail_connection', 'guardrail_policy', 'guardrail_settings', 'external_access_guardrails', 'workflow', 'cluster');
CREATE TYPE "public"."external_agent_kind" AS ENUM('claude', 'codex', 'github-copilot-cli', 'github-copilot-desktop', 'chatgpt-desktop', 'claude-desktop', 'microsoft-copilot-studio');
CREATE TYPE "public"."permission_action" AS ENUM('read', 'create', 'modify', 'delete', 'delegate', 'author', 'share_authored', 'share_non_authored', 'use_shared', 'read_shared_secret', 'write_shared_secret', 'delete_shared_secret');
CREATE TYPE "public"."permission_resource" AS ENUM('mcp_connection', 'skill', 'sandbox', 'inference_provider', 'inference_pool', 'agent', 'api_key', 'observability', 'guardrail_connection', 'guardrail_policy', 'guardrail_event');
CREATE TYPE "public"."system_role" AS ENUM('superadmin', 'workspace_admin');
CREATE TYPE "public"."theme_preference" AS ENUM('system', 'light', 'dark');
CREATE TYPE "public"."workspace_state" AS ENUM('provisioning', 'ready', 'failed', 'deleting');
CREATE TYPE "public"."workspace_type" AS ENUM('general', 'coding');
CREATE TABLE "agent_owners" (
	"organization_id" text NOT NULL,
	"workspace_id" text NOT NULL,
	"agent_name" text NOT NULL,
	"creator_user_id" text NOT NULL,
	"owner_user_id" text NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_owners_workspace_id_agent_name_pk" PRIMARY KEY("workspace_id","agent_name"),
	CONSTRAINT "agent_owners_workspace_agent_organization_uidx" UNIQUE("workspace_id","agent_name","organization_id")
);

CREATE TABLE "agent_share_grants" (
	"share_id" text NOT NULL,
	"capability" "agent_share_capability" NOT NULL,
	CONSTRAINT "agent_share_grants_share_id_capability_pk" PRIMARY KEY("share_id","capability")
);

CREATE TABLE "agent_shares" (
	"id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"workspace_id" text NOT NULL,
	"agent_name" text NOT NULL,
	"target_user_id" text,
	"target_team_id" text,
	"created_by" text NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_shares_target_ck" CHECK (num_nonnulls("agent_shares"."target_user_id", "agent_shares"."target_team_id") = 1)
);

CREATE TABLE "api_key_scopes" (
	"api_key_id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"workspace_id" text NOT NULL,
	"creator_user_id" text NOT NULL,
	"revoked_at" timestamp with time zone,
	"revoked_reason" text,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "api_key_scopes_revocation_reason_ck" CHECK (("api_key_scopes"."revoked_at" IS NULL AND "api_key_scopes"."revoked_reason" IS NULL) OR
        ("api_key_scopes"."revoked_at" IS NOT NULL AND NULLIF(BTRIM("api_key_scopes"."revoked_reason"), '') IS NOT NULL))
);

CREATE TABLE "api_key_targets" (
	"api_key_id" text NOT NULL,
	"target_type" "api_key_target_type" NOT NULL,
	"agent_name" text NOT NULL,
	"workflow_name" text DEFAULT '' NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "api_key_targets_api_key_id_agent_name_workflow_name_pk" PRIMARY KEY("api_key_id","agent_name","workflow_name"),
	CONSTRAINT "api_key_targets_type_ck" CHECK (("api_key_targets"."target_type" = 'agent' AND "api_key_targets"."workflow_name" = '') OR
        ("api_key_targets"."target_type" = 'workflow' AND "api_key_targets"."workflow_name" <> ''))
);

CREATE TABLE "application_guardrails" (
	"client_id" text NOT NULL,
	"installation_id" uuid,
	"policies" jsonb DEFAULT '[]'::jsonb NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "application_guardrails_target" UNIQUE NULLS NOT DISTINCT("client_id","installation_id")
);

CREATE TABLE "cleanup_requests" (
	"id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"workspace_id" text,
	"operation" "destructive_operation" NOT NULL,
	"target_type" "destructive_target" NOT NULL,
	"target_id" text NOT NULL,
	"payload" jsonb NOT NULL,
	"job_id" bigint,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"completed_at" timestamp with time zone,
	CONSTRAINT "cleanup_requests_job_id_unique" UNIQUE("job_id"),
	CONSTRAINT "cleanup_requests_job_ck" CHECK ("cleanup_requests"."job_id" IS NOT NULL OR "cleanup_requests"."completed_at" IS NOT NULL),
	CONSTRAINT "cleanup_requests_operation_target_ck" CHECK (("cleanup_requests"."operation" IN ('membership_disable', 'membership_remove') AND
          "cleanup_requests"."target_type" = 'organization_membership') OR
        ("cleanup_requests"."operation" = 'team_delete' AND "cleanup_requests"."target_type" = 'team') OR
        ("cleanup_requests"."operation" = 'role_reduce' AND "cleanup_requests"."target_type" = 'role') OR
        ("cleanup_requests"."operation" = 'access_revoke' AND "cleanup_requests"."target_type" = 'workspace_access') OR
        ("cleanup_requests"."operation" = 'workspace_delete' AND "cleanup_requests"."target_type" = 'workspace'))
);

CREATE TABLE "coding_projects" (
	"id" text PRIMARY KEY NOT NULL,
	"workspace_id" text NOT NULL,
	"owner_id" text NOT NULL,
	"name" text NOT NULL,
	"repository_id" bigint NOT NULL,
	"repository" text NOT NULL,
	"last_agent_name" text,
	"deleting" boolean DEFAULT false NOT NULL,
	"default_branch" text NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "coding_projects_workspace_id_uidx" UNIQUE("workspace_id","id")
);

CREATE TABLE "coding_threads" (
	"id" text PRIMARY KEY NOT NULL,
	"workspace_id" text NOT NULL,
	"agent_name" text NOT NULL,
	"worktree_id" text NOT NULL,
	"session_id" text,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "coding_threads_session_uidx" UNIQUE("workspace_id","agent_name","session_id")
);

CREATE TABLE "coding_worktrees" (
	"id" text PRIMARY KEY NOT NULL,
	"workspace_id" text NOT NULL,
	"project_id" text NOT NULL,
	"agent_name" text NOT NULL,
	"directory" text NOT NULL,
	"branch" text NOT NULL,
	"ready" boolean DEFAULT false NOT NULL,
	"shared" boolean DEFAULT false NOT NULL,
	"deleting" boolean DEFAULT false NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "coding_worktrees_workspace_agent_id_uidx" UNIQUE("workspace_id","agent_name","id"),
	CONSTRAINT "coding_worktrees_directory_uidx" UNIQUE("workspace_id","agent_name","directory")
);

CREATE TABLE "copilot_studio_agents" (
	"integration_id" text NOT NULL,
	"agent_id" text NOT NULL,
	"client_id" text NOT NULL,
	"last_seen_at" timestamp with time zone,
	CONSTRAINT "copilot_studio_agents_integration_id_agent_id_pk" PRIMARY KEY("integration_id","agent_id"),
	CONSTRAINT "copilot_studio_agents_client_id_unique" UNIQUE("client_id")
);

CREATE TABLE "copilot_studio_integrations" (
	"id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"workspace_id" text NOT NULL,
	"user_id" text NOT NULL,
	"name" text NOT NULL,
	"tenant_id" text NOT NULL,
	"application_id" text NOT NULL,
	"environment_id" text NOT NULL,
	"enabled" boolean DEFAULT false NOT NULL,
	"failure_mode" text DEFAULT 'closed' NOT NULL,
	"policies" jsonb DEFAULT '[]'::jsonb NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"validated_at" timestamp with time zone,
	"last_seen_at" timestamp with time zone,
	"runtime_error" text DEFAULT '' NOT NULL,
	CONSTRAINT "copilot_studio_integrations_tenant_id_application_id_environment_id_unique" UNIQUE("tenant_id","application_id","environment_id"),
	CONSTRAINT "copilot_studio_failure_mode" CHECK ("copilot_studio_integrations"."failure_mode" in ('open', 'closed'))
);

CREATE TABLE "delegation_api_keys" (
	"id" text PRIMARY KEY NOT NULL,
	"grant_id" text NOT NULL,
	"hash" text NOT NULL,
	"start" text NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"expires_at" timestamp with time zone,
	"last_used_at" timestamp with time zone,
	CONSTRAINT "delegation_api_keys_grant_id_unique" UNIQUE("grant_id"),
	CONSTRAINT "delegation_api_keys_hash_unique" UNIQUE("hash")
);

CREATE TABLE "delegation_grants" (
	"id" text PRIMARY KEY NOT NULL,
	"client_id" text NOT NULL,
	"user_id" text NOT NULL,
	"organization_id" text,
	"scopes" text[] NOT NULL,
	"resources" text[] NOT NULL,
	"selection" jsonb NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"approved_at" timestamp with time zone,
	"revoked_at" timestamp with time zone
);

CREATE TABLE "delegation_mcp_sessions" (
	"id" text PRIMARY KEY NOT NULL,
	"grant_id" text NOT NULL,
	"expires_at" timestamp with time zone NOT NULL
);

CREATE TABLE "delegation_transactions" (
	"id" text PRIMARY KEY NOT NULL,
	"client_id" text NOT NULL,
	"user_id" text NOT NULL,
	"session_id" text NOT NULL,
	"authorization_query" text NOT NULL,
	"grant_id" text,
	"scopes" text[] NOT NULL,
	"resources" text[] NOT NULL,
	"expires_at" timestamp with time zone NOT NULL
);

CREATE TABLE "event_trail_events" (
	"id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"workspace_id" text,
	"actor_type" "event_trail_actor" NOT NULL,
	"actor_id" text,
	"target_type" "event_trail_target" NOT NULL,
	"target_id" text NOT NULL,
	"category" text NOT NULL,
	"action" text NOT NULL,
	"result" "event_trail_result" NOT NULL,
	"before" jsonb,
	"after" jsonb,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "event_trail_events_actor_ck" CHECK (("event_trail_events"."actor_type" = 'system' AND "event_trail_events"."actor_id" IS NULL) OR
        ("event_trail_events"."actor_type" <> 'system' AND "event_trail_events"."actor_id" IS NOT NULL)),
	CONSTRAINT "event_trail_events_workspace_target_ck" CHECK ("event_trail_events"."target_type" <> 'workspace' OR
        ("event_trail_events"."workspace_id" IS NOT NULL AND "event_trail_events"."target_id" = "event_trail_events"."workspace_id"))
);

CREATE TABLE "external_agents" (
	"client_id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"workspace_id" text NOT NULL,
	"user_id" text NOT NULL,
	"kind" "external_agent_kind" NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE "github_authorizations" (
	"state" text PRIMARY KEY NOT NULL,
	"user_id" text NOT NULL,
	"session_id" text NOT NULL,
	"verifier" text NOT NULL,
	"expires_at" timestamp with time zone NOT NULL
);

CREATE TABLE "github_connections" (
	"user_id" text PRIMARY KEY NOT NULL,
	"github_user_id" bigint NOT NULL,
	"login" text NOT NULL,
	"access_token" text NOT NULL,
	"refresh_token" text NOT NULL,
	"expires_at" timestamp with time zone NOT NULL,
	"refresh_expires_at" timestamp with time zone NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE "guardrail_client_access" (
	"organization_id" text NOT NULL,
	"workspace_id" text NOT NULL,
	"client_id" text NOT NULL,
	"policies" jsonb DEFAULT '[]'::jsonb NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "guardrail_client_access_organization_id_workspace_id_client_id_pk" PRIMARY KEY("organization_id","workspace_id","client_id")
);

CREATE TABLE "installation_removals" (
	"installation_id" uuid PRIMARY KEY NOT NULL,
	"requested_by" text NOT NULL,
	"requested_at" timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
	"evidence" jsonb NOT NULL,
	"problem" text DEFAULT '' NOT NULL,
	"abandoned_at" timestamp with time zone,
	"abandoned_by" text,
	CONSTRAINT "installation_removals_check" CHECK (("installation_removals"."abandoned_at" IS NULL) = ("installation_removals"."abandoned_by" IS NULL))
);

CREATE TABLE "installations" (
	"id" uuid PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"name" text NOT NULL,
	"cluster_uid" uuid,
	"placement_enabled" boolean DEFAULT false NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"deleted_at" timestamp with time zone,
	CONSTRAINT "installations_cluster_uid_unique" UNIQUE("cluster_uid"),
	CONSTRAINT "installations_id_organization_uidx" UNIQUE("id","organization_id")
);

CREATE TABLE "invitation_roles" (
	"invitation_id" text NOT NULL,
	"role_id" text NOT NULL,
	"organization_id" text NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "invitation_roles_invitation_id_role_id_pk" PRIMARY KEY("invitation_id","role_id")
);

CREATE TABLE "invitation_teams" (
	"invitation_id" text NOT NULL,
	"team_id" text NOT NULL,
	"organization_id" text NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "invitation_teams_invitation_id_team_id_pk" PRIMARY KEY("invitation_id","team_id")
);

CREATE TABLE "last_accessible_contexts" (
	"user_id" text NOT NULL,
	"organization_id" text NOT NULL,
	"workspace_id" text,
	"route" text NOT NULL,
	"installation_id" uuid,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "last_accessible_contexts_user_id_organization_id_pk" PRIMARY KEY("user_id","organization_id")
);

CREATE TABLE "member_roles" (
	"member_id" text NOT NULL,
	"role_id" text NOT NULL,
	"organization_id" text NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "member_roles_member_id_role_id_pk" PRIMARY KEY("member_id","role_id")
);

CREATE TABLE "oauth_client_origins" (
	"client_id" text NOT NULL,
	"origin" text NOT NULL,
	CONSTRAINT "oauth_client_origins_client_id_origin_pk" PRIMARY KEY("client_id","origin")
);

CREATE TABLE "opencode_pairings" (
	"code_hash" text PRIMARY KEY NOT NULL,
	"creator_user_id" text NOT NULL,
	"organization_id" text NOT NULL,
	"workspace_id" text NOT NULL,
	"agent_name" text NOT NULL,
	"key_name" text NOT NULL,
	"expires_in_days" text NOT NULL,
	"expires_at" timestamp with time zone NOT NULL
);

CREATE TABLE "organization_delegation" (
	"organization_id" text PRIMARY KEY NOT NULL,
	"enabled" boolean DEFAULT false NOT NULL
);

CREATE TABLE "organization_removals" (
	"organization_id" text PRIMARY KEY NOT NULL,
	"requested_by" text NOT NULL,
	"requested_at" timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
	"evidence" jsonb NOT NULL,
	"problem" text DEFAULT '' NOT NULL,
	"completed_at" timestamp with time zone
);

CREATE TABLE "permission_grants" (
	"role_id" text NOT NULL,
	"organization_id" text NOT NULL,
	"workspace_id" text,
	"resource" "permission_resource" NOT NULL,
	"action" "permission_action" NOT NULL,
	"locked" boolean DEFAULT false NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "permission_grants_scope_uidx" UNIQUE NULLS NOT DISTINCT("role_id","organization_id","workspace_id","resource","action"),
	CONSTRAINT "permission_grants_resource_action_ck" CHECK (("permission_grants"."resource" = 'agent' AND "permission_grants"."action" IN (
          'author', 'share_authored', 'share_non_authored', 'use_shared',
          'read_shared_secret', 'write_shared_secret', 'delete_shared_secret'
        )) OR ("permission_grants"."resource" IN ('mcp_connection', 'inference_provider') AND "permission_grants"."action"::text = 'delegate' AND "permission_grants"."workspace_id" IS NOT NULL)
        OR ("permission_grants"."resource" <> 'agent' AND "permission_grants"."action" IN (
          'read', 'create', 'modify', 'delete'
        )))
);

CREATE TABLE "role_scopes" (
	"role_id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"workspace_id" text,
	"display_name" text NOT NULL,
	"system_role" "system_role",
	"immutable" boolean DEFAULT false NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "role_scopes_role_organization_uidx" UNIQUE("role_id","organization_id"),
	CONSTRAINT "role_scopes_system_role_ck" CHECK (("role_scopes"."system_role" IS NULL OR "role_scopes"."immutable") AND
        ("role_scopes"."system_role" IS DISTINCT FROM 'superadmin' OR "role_scopes"."workspace_id" IS NULL) AND
        ("role_scopes"."system_role" IS DISTINCT FROM 'workspace_admin' OR "role_scopes"."workspace_id" IS NOT NULL))
);

CREATE TABLE "social_admission_default_roles" (
	"organization_id" text NOT NULL,
	"role_id" text NOT NULL,
	CONSTRAINT "social_admission_default_roles_organization_id_role_id_pk" PRIMARY KEY("organization_id","role_id")
);

CREATE TABLE "social_admission_default_teams" (
	"organization_id" text NOT NULL,
	"team_id" text NOT NULL,
	CONSTRAINT "social_admission_default_teams_organization_id_team_id_pk" PRIMARY KEY("organization_id","team_id")
);

CREATE TABLE "social_admission_github_rules" (
	"id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"github_organization" text NOT NULL,
	"github_team" text,
	CONSTRAINT "social_admission_github_rules_rule_uidx" UNIQUE NULLS NOT DISTINCT("organization_id","github_organization","github_team")
);

CREATE TABLE "social_admission_google_domains" (
	"organization_id" text NOT NULL,
	"domain" text NOT NULL,
	CONSTRAINT "social_admission_google_domains_organization_id_domain_pk" PRIMARY KEY("organization_id","domain")
);

CREATE TABLE "social_admission_policies" (
	"organization_id" text PRIMARY KEY NOT NULL,
	"enabled" boolean DEFAULT false NOT NULL,
	"google_enabled" boolean DEFAULT false NOT NULL,
	"github_enabled" boolean DEFAULT false NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE "team_roles" (
	"team_id" text NOT NULL,
	"role_id" text NOT NULL,
	"organization_id" text NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "team_roles_team_id_role_id_pk" PRIMARY KEY("team_id","role_id")
);

CREATE TABLE "user_preferences" (
	"user_id" text PRIMARY KEY NOT NULL,
	"theme" "theme_preference" DEFAULT 'system' NOT NULL,
	"update_sandbox" boolean DEFAULT false NOT NULL,
	"show_tour_button" boolean DEFAULT true NOT NULL,
	"hide_left_nav_scrollbar" boolean DEFAULT false NOT NULL,
	"follow_up_behavior" text DEFAULT 'steer' NOT NULL,
	"show_reasoning_and_tools" boolean DEFAULT true NOT NULL,
	"created_at" timestamp DEFAULT now() NOT NULL,
	"updated_at" timestamp DEFAULT now() NOT NULL
);

CREATE TABLE "workspace_inherited_resources" (
	"workspace_id" text NOT NULL,
	"organization_id" text NOT NULL,
	"resource" "permission_resource" NOT NULL,
	"resource_name" text NOT NULL,
	"selected" boolean DEFAULT true NOT NULL,
	"applied" boolean DEFAULT true NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "workspace_inherited_resources_workspace_id_resource_resource_name_pk" PRIMARY KEY("workspace_id","resource","resource_name"),
	CONSTRAINT "workspace_inherited_resources_resource_ck" CHECK ("workspace_inherited_resources"."resource"::text IN ('skill', 'sandbox', 'mcp_connection', 'inference_provider', 'guardrail_connection', 'guardrail_policy')),
	CONSTRAINT "workspace_inherited_resources_name_ck" CHECK (NULLIF(BTRIM("workspace_inherited_resources"."resource_name"), '') IS NOT NULL)
);

CREATE TABLE "workspace_removals" (
	"workspace_id" text PRIMARY KEY NOT NULL,
	"installation_id" uuid,
	"namespace" text NOT NULL,
	"uid" text NOT NULL,
	"evidence" jsonb NOT NULL,
	"phase" text DEFAULT 'requested' NOT NULL,
	"problem" text DEFAULT '' NOT NULL
);

CREATE TABLE "workspaces" (
	"id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"name" text NOT NULL,
	"slug" text NOT NULL,
	"namespace" text NOT NULL,
	"installation_id" uuid,
	"worker_uid" text,
	"creation_digest" text,
	"type" "workspace_type" DEFAULT 'general' NOT NULL,
	"state" "workspace_state" DEFAULT 'provisioning' NOT NULL,
	"provisioning_attempt" bigint DEFAULT 1 NOT NULL,
	"inheritance_revision" bigint DEFAULT 1 NOT NULL,
	"failure_reason" text,
	"deleted_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "workspaces_namespace_unique" UNIQUE("namespace"),
	CONSTRAINT "workspaces_id_organization_uidx" UNIQUE("id","organization_id"),
	CONSTRAINT "workspaces_placement_ck" CHECK (("workspaces"."installation_id" IS NULL AND "workspaces"."worker_uid" IS NULL) OR ("workspaces"."installation_id" IS NOT NULL AND "workspaces"."type" = 'general')),
	CONSTRAINT "workspaces_provisioning_attempt_ck" CHECK ("workspaces"."provisioning_attempt" >= 1),
	CONSTRAINT "workspaces_state_failure_reason_ck" CHECK (("workspaces"."state" = 'failed' AND NULLIF(BTRIM("workspaces"."failure_reason"), '') IS NOT NULL) OR
        ("workspaces"."state" <> 'failed' AND "workspaces"."failure_reason" IS NULL))
);

CREATE TABLE "accounts" (
	"id" text PRIMARY KEY NOT NULL,
	"account_id" text NOT NULL,
	"provider_id" text NOT NULL,
	"user_id" text NOT NULL,
	"access_token" text,
	"refresh_token" text,
	"id_token" text,
	"access_token_expires_at" timestamp,
	"refresh_token_expires_at" timestamp,
	"scope" text,
	"password" text,
	"created_at" timestamp DEFAULT now() NOT NULL,
	"updated_at" timestamp NOT NULL
);

CREATE TABLE "apikeys" (
	"id" text PRIMARY KEY NOT NULL,
	"config_id" text DEFAULT 'default' NOT NULL,
	"name" text,
	"start" text,
	"reference_id" text NOT NULL,
	"prefix" text,
	"key" text NOT NULL,
	"refill_interval" integer,
	"refill_amount" integer,
	"last_refill_at" timestamp,
	"enabled" boolean DEFAULT true,
	"rate_limit_enabled" boolean DEFAULT true,
	"rate_limit_time_window" integer DEFAULT 86400000,
	"rate_limit_max" integer DEFAULT 10,
	"request_count" integer DEFAULT 0,
	"remaining" integer,
	"last_request" timestamp,
	"expires_at" timestamp,
	"created_at" timestamp NOT NULL,
	"updated_at" timestamp NOT NULL,
	"permissions" text,
	"metadata" text
);

CREATE TABLE "device_codes" (
	"id" text PRIMARY KEY NOT NULL,
	"device_code" text NOT NULL,
	"user_code" text NOT NULL,
	"user_id" text,
	"expires_at" timestamp NOT NULL,
	"status" text NOT NULL,
	"last_polled_at" timestamp,
	"polling_interval" integer,
	"client_id" text,
	"scope" text,
	"resources" text[],
	"oauth_client_id" text,
	"reference_id" text,
	"session_id" text
);

CREATE TABLE "invitations" (
	"id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"email" text NOT NULL,
	"role" text,
	"team_id" text,
	"status" text DEFAULT 'pending' NOT NULL,
	"expires_at" timestamp NOT NULL,
	"created_at" timestamp DEFAULT now() NOT NULL,
	"inviter_id" text NOT NULL
);

CREATE TABLE "jwks" (
	"id" text PRIMARY KEY NOT NULL,
	"public_key" text NOT NULL,
	"private_key" text NOT NULL,
	"created_at" timestamp NOT NULL,
	"expires_at" timestamp,
	"alg" text,
	"crv" text
);

CREATE TABLE "members" (
	"id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"user_id" text NOT NULL,
	"role" text DEFAULT 'member' NOT NULL,
	"created_at" timestamp NOT NULL,
	"disabled_at" timestamp
);

CREATE TABLE "oauth_access_tokens" (
	"id" text PRIMARY KEY NOT NULL,
	"token" text NOT NULL,
	"client_id" text NOT NULL,
	"session_id" text,
	"user_id" text,
	"reference_id" text,
	"authorization_code_id" text,
	"resources" text[],
	"requested_user_info_claims" text[],
	"refresh_id" text,
	"expires_at" timestamp NOT NULL,
	"created_at" timestamp NOT NULL,
	"revoked" timestamp,
	"confirmation" jsonb,
	"scopes" text[] NOT NULL,
	CONSTRAINT "oauth_access_tokens_token_unique" UNIQUE("token")
);

CREATE TABLE "oauth_client_assertions" (
	"id" text PRIMARY KEY NOT NULL,
	"expires_at" timestamp NOT NULL
);

CREATE TABLE "oauth_client_resources" (
	"id" text PRIMARY KEY NOT NULL,
	"client_id" text NOT NULL,
	"resource_id" text NOT NULL,
	"metadata" jsonb,
	"created_at" timestamp
);

CREATE TABLE "oauth_clients" (
	"id" text PRIMARY KEY NOT NULL,
	"client_id" text NOT NULL,
	"client_secret" text,
	"client_discovery_id" text,
	"disabled" boolean DEFAULT false,
	"skip_consent" boolean,
	"enable_end_session" boolean,
	"subject_type" text,
	"scopes" text[],
	"client_credentials_scopes" text[] DEFAULT '{}',
	"user_id" text,
	"created_at" timestamp,
	"updated_at" timestamp,
	"name" text,
	"uri" text,
	"icon" text,
	"contacts" text[],
	"tos" text,
	"policy" text,
	"software_id" text,
	"software_version" text,
	"software_statement" text,
	"redirect_uris" text[] NOT NULL,
	"post_logout_redirect_uris" text[],
	"backchannel_logout_uri" text,
	"backchannel_logout_session_required" boolean,
	"token_endpoint_auth_method" text,
	"application_type" text,
	"jwks" text,
	"jwks_uri" text,
	"grant_types" text[],
	"response_types" text[],
	"require_pkce" boolean,
	"dpop_bound_access_tokens" boolean DEFAULT false,
	"reference_id" text,
	"metadata" jsonb,
	CONSTRAINT "oauth_clients_client_id_unique" UNIQUE("client_id")
);

CREATE TABLE "oauth_consents" (
	"id" text PRIMARY KEY NOT NULL,
	"client_id" text NOT NULL,
	"user_id" text,
	"reference_id" text,
	"resources" text[],
	"requested_user_info_claims" text[],
	"scopes" text[] NOT NULL,
	"created_at" timestamp NOT NULL,
	"updated_at" timestamp NOT NULL
);

CREATE TABLE "oauth_refresh_tokens" (
	"id" text PRIMARY KEY NOT NULL,
	"token" text NOT NULL,
	"client_id" text NOT NULL,
	"session_id" text,
	"user_id" text NOT NULL,
	"reference_id" text,
	"authorization_code_id" text,
	"resources" text[],
	"requested_user_info_claims" text[],
	"expires_at" timestamp NOT NULL,
	"created_at" timestamp NOT NULL,
	"revoked" timestamp,
	"rotated_at" timestamp,
	"rotation_replay_response" text,
	"rotation_replay_expires_at" timestamp,
	"auth_time" timestamp,
	"confirmation" jsonb,
	"scopes" text[] NOT NULL,
	CONSTRAINT "oauth_refresh_tokens_token_unique" UNIQUE("token")
);

CREATE TABLE "oauth_resources" (
	"id" text PRIMARY KEY NOT NULL,
	"identifier" text NOT NULL,
	"name" text NOT NULL,
	"access_token_ttl" integer,
	"refresh_token_ttl" integer,
	"signing_algorithm" text,
	"signing_key_id" text,
	"allowed_scopes" text[],
	"custom_claims" jsonb,
	"dpop_bound_access_tokens_required" boolean DEFAULT false,
	"disabled" boolean DEFAULT false,
	"created_at" timestamp,
	"updated_at" timestamp,
	"policy_version" integer DEFAULT 1,
	"metadata" jsonb,
	CONSTRAINT "oauth_resources_identifier_unique" UNIQUE("identifier")
);

CREATE TABLE "organization_invitations" (
	"id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"token_hash" text NOT NULL,
	"status" text DEFAULT 'pending' NOT NULL,
	"expires_at" timestamp NOT NULL,
	"inviter_id" text NOT NULL,
	"accepted_by" text,
	"accepted_at" timestamp,
	"created_at" timestamp NOT NULL,
	CONSTRAINT "organization_invitations_token_hash_unique" UNIQUE("token_hash")
);

CREATE TABLE "organization_roles" (
	"id" text PRIMARY KEY NOT NULL,
	"organization_id" text NOT NULL,
	"role" text NOT NULL,
	"permission" text NOT NULL,
	"created_at" timestamp DEFAULT now() NOT NULL,
	"updated_at" timestamp
);

CREATE TABLE "organizations" (
	"id" text PRIMARY KEY NOT NULL,
	"name" text NOT NULL,
	"slug" text NOT NULL,
	"logo" text,
	"created_at" timestamp NOT NULL,
	"metadata" text,
	CONSTRAINT "organizations_slug_unique" UNIQUE("slug")
);

CREATE TABLE "rate_limits" (
	"id" text PRIMARY KEY NOT NULL,
	"key" text NOT NULL,
	"count" integer NOT NULL,
	"last_request" bigint NOT NULL,
	CONSTRAINT "rate_limits_key_unique" UNIQUE("key")
);

CREATE TABLE "sessions" (
	"id" text PRIMARY KEY NOT NULL,
	"expires_at" timestamp NOT NULL,
	"token" text NOT NULL,
	"created_at" timestamp DEFAULT now() NOT NULL,
	"updated_at" timestamp NOT NULL,
	"ip_address" text,
	"user_agent" text,
	"user_id" text NOT NULL,
	"active_organization_id" text,
	"active_team_id" text,
	CONSTRAINT "sessions_token_unique" UNIQUE("token")
);

CREATE TABLE "team_members" (
	"id" text PRIMARY KEY NOT NULL,
	"team_id" text NOT NULL,
	"user_id" text NOT NULL,
	"membership_key" text,
	"created_at" timestamp,
	CONSTRAINT "team_members_membership_key_unique" UNIQUE("membership_key")
);

CREATE TABLE "teams" (
	"id" text PRIMARY KEY NOT NULL,
	"name" text NOT NULL,
	"member_count" integer DEFAULT 0 NOT NULL,
	"organization_id" text NOT NULL,
	"created_at" timestamp NOT NULL,
	"updated_at" timestamp
);

CREATE TABLE "two_factors" (
	"id" text PRIMARY KEY NOT NULL,
	"secret" text NOT NULL,
	"backup_codes" text NOT NULL,
	"user_id" text NOT NULL,
	"verified" boolean DEFAULT true,
	"failed_verification_count" integer DEFAULT 0,
	"locked_until" timestamp
);

CREATE TABLE "users" (
	"id" text PRIMARY KEY NOT NULL,
	"name" text NOT NULL,
	"email" text NOT NULL,
	"email_verified" boolean DEFAULT false NOT NULL,
	"image" text,
	"created_at" timestamp DEFAULT now() NOT NULL,
	"updated_at" timestamp DEFAULT now() NOT NULL,
	"two_factor_enabled" boolean DEFAULT false,
	CONSTRAINT "users_email_unique" UNIQUE("email")
);

CREATE TABLE "verifications" (
	"id" text PRIMARY KEY NOT NULL,
	"identifier" text NOT NULL,
	"value" text NOT NULL,
	"expires_at" timestamp NOT NULL,
	"created_at" timestamp DEFAULT now() NOT NULL,
	"updated_at" timestamp DEFAULT now() NOT NULL
);

ALTER TABLE "agent_owners" ADD CONSTRAINT "agent_owners_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "agent_owners" ADD CONSTRAINT "agent_owners_workspace_id_workspaces_id_fk" FOREIGN KEY ("workspace_id") REFERENCES "public"."workspaces"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "agent_owners" ADD CONSTRAINT "agent_owners_creator_user_id_users_id_fk" FOREIGN KEY ("creator_user_id") REFERENCES "public"."users"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "agent_owners" ADD CONSTRAINT "agent_owners_owner_user_id_users_id_fk" FOREIGN KEY ("owner_user_id") REFERENCES "public"."users"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "agent_owners" ADD CONSTRAINT "agent_owners_workspace_organization_fk" FOREIGN KEY ("workspace_id","organization_id") REFERENCES "public"."workspaces"("id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "agent_share_grants" ADD CONSTRAINT "agent_share_grants_share_id_agent_shares_id_fk" FOREIGN KEY ("share_id") REFERENCES "public"."agent_shares"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "agent_shares" ADD CONSTRAINT "agent_shares_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "agent_shares" ADD CONSTRAINT "agent_shares_workspace_id_workspaces_id_fk" FOREIGN KEY ("workspace_id") REFERENCES "public"."workspaces"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "agent_shares" ADD CONSTRAINT "agent_shares_target_user_id_users_id_fk" FOREIGN KEY ("target_user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "agent_shares" ADD CONSTRAINT "agent_shares_target_team_id_teams_id_fk" FOREIGN KEY ("target_team_id") REFERENCES "public"."teams"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "agent_shares" ADD CONSTRAINT "agent_shares_created_by_users_id_fk" FOREIGN KEY ("created_by") REFERENCES "public"."users"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "agent_shares" ADD CONSTRAINT "agent_shares_owner_fk" FOREIGN KEY ("workspace_id","agent_name","organization_id") REFERENCES "public"."agent_owners"("workspace_id","agent_name","organization_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "api_key_scopes" ADD CONSTRAINT "api_key_scopes_api_key_id_apikeys_id_fk" FOREIGN KEY ("api_key_id") REFERENCES "public"."apikeys"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "api_key_scopes" ADD CONSTRAINT "api_key_scopes_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "api_key_scopes" ADD CONSTRAINT "api_key_scopes_workspace_id_workspaces_id_fk" FOREIGN KEY ("workspace_id") REFERENCES "public"."workspaces"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "api_key_scopes" ADD CONSTRAINT "api_key_scopes_creator_user_id_users_id_fk" FOREIGN KEY ("creator_user_id") REFERENCES "public"."users"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "api_key_scopes" ADD CONSTRAINT "api_key_scopes_workspace_organization_fk" FOREIGN KEY ("workspace_id","organization_id") REFERENCES "public"."workspaces"("id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "api_key_targets" ADD CONSTRAINT "api_key_targets_api_key_id_api_key_scopes_api_key_id_fk" FOREIGN KEY ("api_key_id") REFERENCES "public"."api_key_scopes"("api_key_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "application_guardrails" ADD CONSTRAINT "application_guardrails_client_id_oauth_clients_client_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."oauth_clients"("client_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "application_guardrails" ADD CONSTRAINT "application_guardrails_installation_id_installations_id_fk" FOREIGN KEY ("installation_id") REFERENCES "public"."installations"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "cleanup_requests" ADD CONSTRAINT "cleanup_requests_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "cleanup_requests" ADD CONSTRAINT "cleanup_requests_workspace_organization_fk" FOREIGN KEY ("workspace_id","organization_id") REFERENCES "public"."workspaces"("id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "coding_projects" ADD CONSTRAINT "coding_projects_workspace_id_workspaces_id_fk" FOREIGN KEY ("workspace_id") REFERENCES "public"."workspaces"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "coding_projects" ADD CONSTRAINT "coding_projects_owner_id_users_id_fk" FOREIGN KEY ("owner_id") REFERENCES "public"."users"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "coding_threads" ADD CONSTRAINT "coding_threads_workspace_id_agent_name_worktree_id_coding_worktrees_workspace_id_agent_name_id_fk" FOREIGN KEY ("workspace_id","agent_name","worktree_id") REFERENCES "public"."coding_worktrees"("workspace_id","agent_name","id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "coding_worktrees" ADD CONSTRAINT "coding_worktrees_workspace_id_project_id_coding_projects_workspace_id_id_fk" FOREIGN KEY ("workspace_id","project_id") REFERENCES "public"."coding_projects"("workspace_id","id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "copilot_studio_agents" ADD CONSTRAINT "copilot_studio_agents_integration_id_copilot_studio_integrations_id_fk" FOREIGN KEY ("integration_id") REFERENCES "public"."copilot_studio_integrations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "copilot_studio_agents" ADD CONSTRAINT "copilot_studio_agents_client_id_external_agents_client_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."external_agents"("client_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "copilot_studio_integrations" ADD CONSTRAINT "copilot_studio_integrations_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "copilot_studio_integrations" ADD CONSTRAINT "copilot_studio_integrations_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "copilot_studio_integrations" ADD CONSTRAINT "copilot_studio_integrations_workspace_id_organization_id_workspaces_id_organization_id_fk" FOREIGN KEY ("workspace_id","organization_id") REFERENCES "public"."workspaces"("id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "delegation_api_keys" ADD CONSTRAINT "delegation_api_keys_grant_id_delegation_grants_id_fk" FOREIGN KEY ("grant_id") REFERENCES "public"."delegation_grants"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "delegation_grants" ADD CONSTRAINT "delegation_grants_client_id_oauth_clients_client_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."oauth_clients"("client_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "delegation_grants" ADD CONSTRAINT "delegation_grants_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "delegation_grants" ADD CONSTRAINT "delegation_grants_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "delegation_mcp_sessions" ADD CONSTRAINT "delegation_mcp_sessions_grant_id_delegation_grants_id_fk" FOREIGN KEY ("grant_id") REFERENCES "public"."delegation_grants"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "delegation_transactions" ADD CONSTRAINT "delegation_transactions_client_id_oauth_clients_client_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."oauth_clients"("client_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "delegation_transactions" ADD CONSTRAINT "delegation_transactions_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "delegation_transactions" ADD CONSTRAINT "delegation_transactions_session_id_sessions_id_fk" FOREIGN KEY ("session_id") REFERENCES "public"."sessions"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "delegation_transactions" ADD CONSTRAINT "delegation_transactions_grant_id_delegation_grants_id_fk" FOREIGN KEY ("grant_id") REFERENCES "public"."delegation_grants"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "event_trail_events" ADD CONSTRAINT "event_trail_events_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "external_agents" ADD CONSTRAINT "external_agents_client_id_oauth_clients_client_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."oauth_clients"("client_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "external_agents" ADD CONSTRAINT "external_agents_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "external_agents" ADD CONSTRAINT "external_agents_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "external_agents" ADD CONSTRAINT "external_agents_workspace_organization_fk" FOREIGN KEY ("workspace_id","organization_id") REFERENCES "public"."workspaces"("id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "github_authorizations" ADD CONSTRAINT "github_authorizations_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "github_authorizations" ADD CONSTRAINT "github_authorizations_session_id_sessions_id_fk" FOREIGN KEY ("session_id") REFERENCES "public"."sessions"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "github_connections" ADD CONSTRAINT "github_connections_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "guardrail_client_access" ADD CONSTRAINT "guardrail_client_access_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "guardrail_client_access" ADD CONSTRAINT "guardrail_client_access_client_id_oauth_clients_client_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."oauth_clients"("client_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "guardrail_client_access" ADD CONSTRAINT "guardrail_client_access_workspace_organization_fk" FOREIGN KEY ("workspace_id","organization_id") REFERENCES "public"."workspaces"("id","organization_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "installation_removals" ADD CONSTRAINT "installation_removals_installation_id_installations_id_fk" FOREIGN KEY ("installation_id") REFERENCES "public"."installations"("id") ON DELETE no action ON UPDATE no action;
ALTER TABLE "installations" ADD CONSTRAINT "installations_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "invitation_roles" ADD CONSTRAINT "invitation_roles_invitation_id_organization_invitations_id_fk" FOREIGN KEY ("invitation_id") REFERENCES "public"."organization_invitations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "invitation_roles" ADD CONSTRAINT "invitation_roles_role_organization_fk" FOREIGN KEY ("role_id","organization_id") REFERENCES "public"."role_scopes"("role_id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "invitation_teams" ADD CONSTRAINT "invitation_teams_invitation_id_organization_invitations_id_fk" FOREIGN KEY ("invitation_id") REFERENCES "public"."organization_invitations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "invitation_teams" ADD CONSTRAINT "invitation_teams_team_id_teams_id_fk" FOREIGN KEY ("team_id") REFERENCES "public"."teams"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "invitation_teams" ADD CONSTRAINT "invitation_teams_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "last_accessible_contexts" ADD CONSTRAINT "last_accessible_contexts_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "last_accessible_contexts" ADD CONSTRAINT "last_accessible_contexts_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "last_accessible_contexts" ADD CONSTRAINT "last_accessible_contexts_installation_id_installations_id_fk" FOREIGN KEY ("installation_id") REFERENCES "public"."installations"("id") ON DELETE set null ON UPDATE no action;
ALTER TABLE "last_accessible_contexts" ADD CONSTRAINT "last_accessible_contexts_workspace_organization_fk" FOREIGN KEY ("workspace_id","organization_id") REFERENCES "public"."workspaces"("id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "member_roles" ADD CONSTRAINT "member_roles_member_id_members_id_fk" FOREIGN KEY ("member_id") REFERENCES "public"."members"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "member_roles" ADD CONSTRAINT "member_roles_role_organization_fk" FOREIGN KEY ("role_id","organization_id") REFERENCES "public"."role_scopes"("role_id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "oauth_client_origins" ADD CONSTRAINT "oauth_client_origins_client_id_oauth_clients_client_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."oauth_clients"("client_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "opencode_pairings" ADD CONSTRAINT "opencode_pairings_creator_user_id_users_id_fk" FOREIGN KEY ("creator_user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "opencode_pairings" ADD CONSTRAINT "opencode_pairings_agent_fk" FOREIGN KEY ("workspace_id","agent_name","organization_id") REFERENCES "public"."agent_owners"("workspace_id","agent_name","organization_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "organization_delegation" ADD CONSTRAINT "organization_delegation_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "organization_removals" ADD CONSTRAINT "organization_removals_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE no action ON UPDATE no action;
ALTER TABLE "permission_grants" ADD CONSTRAINT "permission_grants_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "permission_grants" ADD CONSTRAINT "permission_grants_role_organization_fk" FOREIGN KEY ("role_id","organization_id") REFERENCES "public"."role_scopes"("role_id","organization_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "permission_grants" ADD CONSTRAINT "permission_grants_workspace_organization_fk" FOREIGN KEY ("workspace_id","organization_id") REFERENCES "public"."workspaces"("id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "role_scopes" ADD CONSTRAINT "role_scopes_role_id_organization_roles_id_fk" FOREIGN KEY ("role_id") REFERENCES "public"."organization_roles"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "role_scopes" ADD CONSTRAINT "role_scopes_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "role_scopes" ADD CONSTRAINT "role_scopes_workspace_organization_fk" FOREIGN KEY ("workspace_id","organization_id") REFERENCES "public"."workspaces"("id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "social_admission_default_roles" ADD CONSTRAINT "social_admission_default_roles_organization_id_social_admission_policies_organization_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."social_admission_policies"("organization_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "social_admission_default_roles" ADD CONSTRAINT "social_default_roles_role_organization_fk" FOREIGN KEY ("role_id","organization_id") REFERENCES "public"."role_scopes"("role_id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "social_admission_default_teams" ADD CONSTRAINT "social_admission_default_teams_organization_id_social_admission_policies_organization_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."social_admission_policies"("organization_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "social_admission_default_teams" ADD CONSTRAINT "social_admission_default_teams_team_id_teams_id_fk" FOREIGN KEY ("team_id") REFERENCES "public"."teams"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "social_admission_github_rules" ADD CONSTRAINT "social_admission_github_rules_organization_id_social_admission_policies_organization_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."social_admission_policies"("organization_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "social_admission_google_domains" ADD CONSTRAINT "social_admission_google_domains_organization_id_social_admission_policies_organization_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."social_admission_policies"("organization_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "social_admission_policies" ADD CONSTRAINT "social_admission_policies_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "team_roles" ADD CONSTRAINT "team_roles_team_id_teams_id_fk" FOREIGN KEY ("team_id") REFERENCES "public"."teams"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "team_roles" ADD CONSTRAINT "team_roles_role_organization_fk" FOREIGN KEY ("role_id","organization_id") REFERENCES "public"."role_scopes"("role_id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "user_preferences" ADD CONSTRAINT "user_preferences_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "workspace_inherited_resources" ADD CONSTRAINT "workspace_inherited_resources_workspace_organization_fk" FOREIGN KEY ("workspace_id","organization_id") REFERENCES "public"."workspaces"("id","organization_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "workspace_removals" ADD CONSTRAINT "workspace_removals_workspace_id_workspaces_id_fk" FOREIGN KEY ("workspace_id") REFERENCES "public"."workspaces"("id") ON DELETE no action ON UPDATE no action;
ALTER TABLE "workspaces" ADD CONSTRAINT "workspaces_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "workspaces" ADD CONSTRAINT "workspaces_installation_organization_fk" FOREIGN KEY ("installation_id","organization_id") REFERENCES "public"."installations"("id","organization_id") ON DELETE restrict ON UPDATE no action;
ALTER TABLE "accounts" ADD CONSTRAINT "accounts_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "invitations" ADD CONSTRAINT "invitations_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "invitations" ADD CONSTRAINT "invitations_inviter_id_users_id_fk" FOREIGN KEY ("inviter_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "members" ADD CONSTRAINT "members_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "members" ADD CONSTRAINT "members_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "oauth_access_tokens" ADD CONSTRAINT "oauth_access_tokens_client_id_oauth_clients_client_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."oauth_clients"("client_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "oauth_access_tokens" ADD CONSTRAINT "oauth_access_tokens_session_id_sessions_id_fk" FOREIGN KEY ("session_id") REFERENCES "public"."sessions"("id") ON DELETE set null ON UPDATE no action;
ALTER TABLE "oauth_access_tokens" ADD CONSTRAINT "oauth_access_tokens_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "oauth_access_tokens" ADD CONSTRAINT "oauth_access_tokens_refresh_id_oauth_refresh_tokens_id_fk" FOREIGN KEY ("refresh_id") REFERENCES "public"."oauth_refresh_tokens"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "oauth_client_resources" ADD CONSTRAINT "oauth_client_resources_client_id_oauth_clients_client_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."oauth_clients"("client_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "oauth_client_resources" ADD CONSTRAINT "oauth_client_resources_resource_id_oauth_resources_identifier_fk" FOREIGN KEY ("resource_id") REFERENCES "public"."oauth_resources"("identifier") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "oauth_clients" ADD CONSTRAINT "oauth_clients_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "oauth_consents" ADD CONSTRAINT "oauth_consents_client_id_oauth_clients_client_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."oauth_clients"("client_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "oauth_consents" ADD CONSTRAINT "oauth_consents_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "oauth_refresh_tokens" ADD CONSTRAINT "oauth_refresh_tokens_client_id_oauth_clients_client_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."oauth_clients"("client_id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "oauth_refresh_tokens" ADD CONSTRAINT "oauth_refresh_tokens_session_id_sessions_id_fk" FOREIGN KEY ("session_id") REFERENCES "public"."sessions"("id") ON DELETE set null ON UPDATE no action;
ALTER TABLE "oauth_refresh_tokens" ADD CONSTRAINT "oauth_refresh_tokens_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "organization_invitations" ADD CONSTRAINT "organization_invitations_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "organization_invitations" ADD CONSTRAINT "organization_invitations_inviter_id_users_id_fk" FOREIGN KEY ("inviter_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "organization_invitations" ADD CONSTRAINT "organization_invitations_accepted_by_users_id_fk" FOREIGN KEY ("accepted_by") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "organization_roles" ADD CONSTRAINT "organization_roles_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "sessions" ADD CONSTRAINT "sessions_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "team_members" ADD CONSTRAINT "team_members_team_id_teams_id_fk" FOREIGN KEY ("team_id") REFERENCES "public"."teams"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "team_members" ADD CONSTRAINT "team_members_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "teams" ADD CONSTRAINT "teams_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE cascade ON UPDATE no action;
ALTER TABLE "two_factors" ADD CONSTRAINT "two_factors_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;
CREATE INDEX "agent_owners_organization_owner_idx" ON "agent_owners" USING btree ("organization_id","owner_user_id");
CREATE UNIQUE INDEX "agent_shares_user_uidx" ON "agent_shares" USING btree ("workspace_id","agent_name","target_user_id") WHERE "agent_shares"."target_user_id" IS NOT NULL;
CREATE UNIQUE INDEX "agent_shares_team_uidx" ON "agent_shares" USING btree ("workspace_id","agent_name","target_team_id") WHERE "agent_shares"."target_team_id" IS NOT NULL;
CREATE INDEX "agent_shares_workspace_agent_idx" ON "agent_shares" USING btree ("workspace_id","agent_name");
CREATE INDEX "agent_shares_target_user_idx" ON "agent_shares" USING btree ("target_user_id","organization_id","agent_name") WHERE "agent_shares"."target_user_id" IS NOT NULL;
CREATE INDEX "agent_shares_target_team_idx" ON "agent_shares" USING btree ("target_team_id","organization_id","agent_name") WHERE "agent_shares"."target_team_id" IS NOT NULL;
CREATE INDEX "api_key_scopes_workspace_idx" ON "api_key_scopes" USING btree ("organization_id","workspace_id");
CREATE INDEX "api_key_scopes_creator_idx" ON "api_key_scopes" USING btree ("organization_id","creator_user_id");
CREATE INDEX "api_key_scopes_revoked_idx" ON "api_key_scopes" USING btree ("organization_id","workspace_id","revoked_at");
CREATE INDEX "api_key_targets_agent_idx" ON "api_key_targets" USING btree ("agent_name");
CREATE INDEX "coding_projects_owner_idx" ON "coding_projects" USING btree ("workspace_id","owner_id");
CREATE INDEX "coding_threads_worktree_idx" ON "coding_threads" USING btree ("worktree_id");
CREATE INDEX "copilot_studio_integrations_workspace_idx" ON "copilot_studio_integrations" USING btree ("organization_id","workspace_id","id");
CREATE INDEX "delegation_grants_user_client_idx" ON "delegation_grants" USING btree ("user_id","client_id");
CREATE INDEX "delegation_transactions_user_client_idx" ON "delegation_transactions" USING btree ("user_id","client_id");
CREATE INDEX "event_trail_events_organization_created_idx" ON "event_trail_events" USING btree ("organization_id","created_at","id");
CREATE INDEX "event_trail_events_workspace_created_idx" ON "event_trail_events" USING btree ("workspace_id","created_at");
CREATE INDEX "event_trail_events_organization_actor_created_idx" ON "event_trail_events" USING btree ("organization_id","actor_id","created_at","id");
CREATE INDEX "event_trail_events_created_idx" ON "event_trail_events" USING btree ("created_at");
CREATE INDEX "external_agents_workspace_idx" ON "external_agents" USING btree ("organization_id","workspace_id");
CREATE UNIQUE INDEX "installations_organization_name_uidx" ON "installations" USING btree ("organization_id",lower("name")) WHERE "installations"."deleted_at" IS NULL;
CREATE INDEX "invitation_roles_role_organization_idx" ON "invitation_roles" USING btree ("role_id","organization_id");
CREATE INDEX "member_roles_role_organization_idx" ON "member_roles" USING btree ("role_id","organization_id");
CREATE INDEX "oauth_client_origins_origin_index" ON "oauth_client_origins" USING btree ("origin");
CREATE INDEX "opencode_pairings_expires_at_idx" ON "opencode_pairings" USING btree ("expires_at");
CREATE INDEX "permission_grants_scope_idx" ON "permission_grants" USING btree ("organization_id","workspace_id");
CREATE UNIQUE INDEX "role_scopes_organization_name_uidx" ON "role_scopes" USING btree ("organization_id",lower(btrim("display_name"))) WHERE "role_scopes"."workspace_id" IS NULL;
CREATE UNIQUE INDEX "role_scopes_workspace_name_uidx" ON "role_scopes" USING btree ("organization_id","workspace_id",lower(btrim("display_name"))) WHERE "role_scopes"."workspace_id" IS NOT NULL;
CREATE UNIQUE INDEX "role_scopes_organization_system_uidx" ON "role_scopes" USING btree ("organization_id","system_role") WHERE "role_scopes"."system_role" IS NOT NULL AND "role_scopes"."workspace_id" IS NULL;
CREATE UNIQUE INDEX "role_scopes_workspace_system_uidx" ON "role_scopes" USING btree ("organization_id","workspace_id","system_role") WHERE "role_scopes"."system_role" IS NOT NULL AND "role_scopes"."workspace_id" IS NOT NULL;
CREATE INDEX "role_scopes_organization_idx" ON "role_scopes" USING btree ("organization_id");
CREATE INDEX "team_roles_role_organization_idx" ON "team_roles" USING btree ("role_id","organization_id");
CREATE INDEX "workspace_inherited_resources_organization_resource_idx" ON "workspace_inherited_resources" USING btree ("organization_id","resource","resource_name");
CREATE UNIQUE INDEX "workspaces_organization_slug_uidx" ON "workspaces" USING btree ("organization_id","slug");
CREATE INDEX "workspaces_organization_state_idx" ON "workspaces" USING btree ("organization_id","state");
CREATE INDEX "accounts_userId_idx" ON "accounts" USING btree ("user_id");
CREATE INDEX "apikeys_configId_idx" ON "apikeys" USING btree ("config_id");
CREATE INDEX "apikeys_referenceId_idx" ON "apikeys" USING btree ("reference_id");
CREATE INDEX "apikeys_key_idx" ON "apikeys" USING btree ("key");
CREATE UNIQUE INDEX "deviceCodes_deviceCode_uidx" ON "device_codes" USING btree ("device_code");
CREATE UNIQUE INDEX "deviceCodes_userCode_uidx" ON "device_codes" USING btree ("user_code");
CREATE INDEX "invitations_organizationId_idx" ON "invitations" USING btree ("organization_id");
CREATE INDEX "invitations_email_idx" ON "invitations" USING btree ("email");
CREATE INDEX "members_organizationId_idx" ON "members" USING btree ("organization_id");
CREATE INDEX "members_userId_idx" ON "members" USING btree ("user_id");
CREATE INDEX "oauthAccessTokens_clientId_idx" ON "oauth_access_tokens" USING btree ("client_id");
CREATE INDEX "oauthAccessTokens_sessionId_idx" ON "oauth_access_tokens" USING btree ("session_id");
CREATE INDEX "oauthAccessTokens_userId_idx" ON "oauth_access_tokens" USING btree ("user_id");
CREATE INDEX "oauthAccessTokens_authorizationCodeId_idx" ON "oauth_access_tokens" USING btree ("authorization_code_id");
CREATE INDEX "oauthAccessTokens_refreshId_idx" ON "oauth_access_tokens" USING btree ("refresh_id");
CREATE UNIQUE INDEX "oauthClientResources_clientId_resourceId_uidx" ON "oauth_client_resources" USING btree ("client_id","resource_id");
CREATE INDEX "oauthClientResources_clientId_idx" ON "oauth_client_resources" USING btree ("client_id");
CREATE INDEX "oauthClientResources_resourceId_idx" ON "oauth_client_resources" USING btree ("resource_id");
CREATE INDEX "oauthClients_userId_idx" ON "oauth_clients" USING btree ("user_id");
CREATE INDEX "oauthConsents_clientId_idx" ON "oauth_consents" USING btree ("client_id");
CREATE INDEX "oauthConsents_userId_idx" ON "oauth_consents" USING btree ("user_id");
CREATE INDEX "oauthRefreshTokens_clientId_idx" ON "oauth_refresh_tokens" USING btree ("client_id");
CREATE INDEX "oauthRefreshTokens_sessionId_idx" ON "oauth_refresh_tokens" USING btree ("session_id");
CREATE INDEX "oauthRefreshTokens_userId_idx" ON "oauth_refresh_tokens" USING btree ("user_id");
CREATE INDEX "oauthRefreshTokens_authorizationCodeId_idx" ON "oauth_refresh_tokens" USING btree ("authorization_code_id");
CREATE INDEX "organizationInvitations_organizationId_idx" ON "organization_invitations" USING btree ("organization_id");
CREATE INDEX "organizationRoles_organizationId_idx" ON "organization_roles" USING btree ("organization_id");
CREATE INDEX "organizationRoles_role_idx" ON "organization_roles" USING btree ("role");
CREATE INDEX "sessions_userId_idx" ON "sessions" USING btree ("user_id");
CREATE INDEX "teamMembers_teamId_idx" ON "team_members" USING btree ("team_id");
CREATE INDEX "teamMembers_userId_idx" ON "team_members" USING btree ("user_id");
CREATE INDEX "teams_organizationId_idx" ON "teams" USING btree ("organization_id");
CREATE INDEX "twoFactors_secret_idx" ON "two_factors" USING btree ("secret");
CREATE INDEX "twoFactors_userId_idx" ON "two_factors" USING btree ("user_id");
CREATE INDEX "verifications_identifier_idx" ON "verifications" USING btree ("identifier");
CREATE VIEW "public"."member_role_assignments" AS (
  SELECT
    members.id AS member_id,
    members.user_id,
    member_roles.organization_id,
    member_roles.role_id,
    NULL::text AS team_id
  FROM member_roles
  JOIN members
    ON members.id = member_roles.member_id
    AND members.organization_id = member_roles.organization_id

  UNION ALL

  SELECT
    members.id AS member_id,
    members.user_id,
    team_roles.organization_id,
    team_roles.role_id,
    teams.id AS team_id
  FROM team_roles
  JOIN teams
    ON teams.id = team_roles.team_id
    AND teams.organization_id = team_roles.organization_id
  JOIN team_members
    ON team_members.team_id = teams.id
  JOIN members
    ON members.user_id = team_members.user_id
    AND members.organization_id = teams.organization_id
);
