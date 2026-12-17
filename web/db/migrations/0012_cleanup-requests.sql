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
--> statement-breakpoint
ALTER TABLE "cleanup_requests" ADD CONSTRAINT "cleanup_requests_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE restrict ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "cleanup_requests" ADD CONSTRAINT "cleanup_requests_workspace_organization_fk" FOREIGN KEY ("workspace_id","organization_id") REFERENCES "public"."workspaces"("id","organization_id") ON DELETE restrict ON UPDATE no action;--> statement-breakpoint
-- The gateway migration transfers these rows once River's tables exist.
ALTER TABLE "cleanup_jobs" RENAME TO "legacy_cleanup_jobs";
