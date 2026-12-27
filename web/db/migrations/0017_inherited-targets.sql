ALTER TABLE "last_accessible_contexts" ADD COLUMN "installation_id" uuid;--> statement-breakpoint
ALTER TABLE "workspace_inherited_resources" ADD COLUMN "selected" boolean DEFAULT true NOT NULL;--> statement-breakpoint
ALTER TABLE "workspace_inherited_resources" ADD COLUMN "applied" boolean DEFAULT true NOT NULL;--> statement-breakpoint
ALTER TABLE "workspaces" ADD COLUMN "inheritance_revision" bigint DEFAULT 1 NOT NULL;--> statement-breakpoint
ALTER TABLE "last_accessible_contexts" ADD CONSTRAINT "last_accessible_contexts_installation_id_installations_id_fk" FOREIGN KEY ("installation_id") REFERENCES "public"."installations"("id") ON DELETE set null ON UPDATE no action;