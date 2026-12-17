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
--> statement-breakpoint
ALTER TABLE "opencode_pairings" ADD CONSTRAINT "opencode_pairings_creator_user_id_users_id_fk" FOREIGN KEY ("creator_user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "opencode_pairings" ADD CONSTRAINT "opencode_pairings_agent_fk" FOREIGN KEY ("workspace_id","agent_name","organization_id") REFERENCES "public"."agent_owners"("workspace_id","agent_name","organization_id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
CREATE INDEX "opencode_pairings_creator_expiry_idx" ON "opencode_pairings" USING btree ("creator_user_id","organization_id","expires_at");