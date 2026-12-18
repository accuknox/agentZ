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
ALTER TABLE "api_key_targets" ADD COLUMN "created_at" timestamp with time zone;--> statement-breakpoint
UPDATE "api_key_targets" SET "created_at" = "api_key_scopes"."created_at" FROM "api_key_scopes" WHERE "api_key_scopes"."api_key_id" = "api_key_targets"."api_key_id";--> statement-breakpoint
ALTER TABLE "api_key_targets" ALTER COLUMN "created_at" SET DEFAULT now();--> statement-breakpoint
ALTER TABLE "api_key_targets" ALTER COLUMN "created_at" SET NOT NULL;--> statement-breakpoint
ALTER TABLE "opencode_pairings" ADD CONSTRAINT "opencode_pairings_creator_user_id_users_id_fk" FOREIGN KEY ("creator_user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "opencode_pairings" ADD CONSTRAINT "opencode_pairings_agent_fk" FOREIGN KEY ("workspace_id","agent_name","organization_id") REFERENCES "public"."agent_owners"("workspace_id","agent_name","organization_id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
CREATE INDEX "opencode_pairings_expires_at_idx" ON "opencode_pairings" USING btree ("expires_at");