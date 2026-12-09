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
--> statement-breakpoint
ALTER TABLE "delegation_api_keys" ADD CONSTRAINT "delegation_api_keys_grant_id_delegation_grants_id_fk" FOREIGN KEY ("grant_id") REFERENCES "public"."delegation_grants"("id") ON DELETE cascade ON UPDATE no action;