ALTER TYPE "public"."event_trail_target" ADD VALUE 'cluster';--> statement-breakpoint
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
--> statement-breakpoint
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
--> statement-breakpoint
CREATE TABLE "organization_removals" (
	"organization_id" text PRIMARY KEY NOT NULL,
	"requested_by" text NOT NULL,
	"requested_at" timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
	"evidence" jsonb NOT NULL,
	"problem" text DEFAULT '' NOT NULL,
	"completed_at" timestamp with time zone
);
--> statement-breakpoint
CREATE TABLE "workspace_removals" (
	"workspace_id" text PRIMARY KEY NOT NULL,
	"installation_id" uuid,
	"namespace" text NOT NULL,
	"uid" text NOT NULL,
	"evidence" jsonb NOT NULL,
	"phase" text DEFAULT 'requested' NOT NULL,
	"problem" text DEFAULT '' NOT NULL
);
--> statement-breakpoint
ALTER TABLE "application_guardrails" DROP CONSTRAINT "application_guardrails_pkey";--> statement-breakpoint
ALTER TABLE "application_guardrails" ADD COLUMN "installation_id" uuid;--> statement-breakpoint
ALTER TABLE "last_accessible_contexts" ADD COLUMN "installation_id" uuid;--> statement-breakpoint
ALTER TABLE "workspace_inherited_resources" ADD COLUMN "selected" boolean DEFAULT true NOT NULL;--> statement-breakpoint
ALTER TABLE "workspace_inherited_resources" ADD COLUMN "applied" boolean DEFAULT true NOT NULL;--> statement-breakpoint
ALTER TABLE "workspaces" ADD COLUMN "installation_id" uuid;--> statement-breakpoint
ALTER TABLE "workspaces" ADD COLUMN "worker_uid" text;--> statement-breakpoint
ALTER TABLE "workspaces" ADD COLUMN "creation_digest" text;--> statement-breakpoint
ALTER TABLE "workspaces" ADD COLUMN "inheritance_revision" bigint DEFAULT 1 NOT NULL;--> statement-breakpoint
ALTER TABLE "installation_removals" ADD CONSTRAINT "installation_removals_installation_id_installations_id_fk" FOREIGN KEY ("installation_id") REFERENCES "public"."installations"("id") ON DELETE no action ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "installations" ADD CONSTRAINT "installations_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE restrict ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "organization_removals" ADD CONSTRAINT "organization_removals_organization_id_organizations_id_fk" FOREIGN KEY ("organization_id") REFERENCES "public"."organizations"("id") ON DELETE no action ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "workspace_removals" ADD CONSTRAINT "workspace_removals_workspace_id_workspaces_id_fk" FOREIGN KEY ("workspace_id") REFERENCES "public"."workspaces"("id") ON DELETE no action ON UPDATE no action;--> statement-breakpoint
CREATE UNIQUE INDEX "installations_organization_name_uidx" ON "installations" USING btree ("organization_id",lower("name")) WHERE "installations"."deleted_at" IS NULL;--> statement-breakpoint
ALTER TABLE "application_guardrails" ADD CONSTRAINT "application_guardrails_installation_id_installations_id_fk" FOREIGN KEY ("installation_id") REFERENCES "public"."installations"("id") ON DELETE restrict ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "last_accessible_contexts" ADD CONSTRAINT "last_accessible_contexts_installation_id_installations_id_fk" FOREIGN KEY ("installation_id") REFERENCES "public"."installations"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "workspaces" ADD CONSTRAINT "workspaces_installation_organization_fk" FOREIGN KEY ("installation_id","organization_id") REFERENCES "public"."installations"("id","organization_id") ON DELETE restrict ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "application_guardrails" ADD CONSTRAINT "application_guardrails_target" UNIQUE NULLS NOT DISTINCT("client_id","installation_id");--> statement-breakpoint
ALTER TABLE "workspaces" ADD CONSTRAINT "workspaces_placement_ck" CHECK (("workspaces"."installation_id" IS NULL AND "workspaces"."worker_uid" IS NULL) OR ("workspaces"."installation_id" IS NOT NULL AND "workspaces"."type" = 'general'));
--> statement-breakpoint
CREATE FUNCTION protect_workspace_placement() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.installation_id IS DISTINCT FROM OLD.installation_id
    OR NEW.organization_id IS DISTINCT FROM OLD.organization_id
    OR (OLD.worker_uid IS NOT NULL AND NEW.worker_uid IS DISTINCT FROM OLD.worker_uid)
  THEN
    RAISE EXCEPTION 'Workspace placement cannot change';
  END IF;
  RETURN NEW;
END
$$;
--> statement-breakpoint
CREATE TRIGGER protect_workspace_placement BEFORE UPDATE OF organization_id, installation_id, worker_uid ON workspaces
FOR EACH ROW EXECUTE FUNCTION protect_workspace_placement();
