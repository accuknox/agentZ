ALTER TABLE "installations" ADD COLUMN "placement_enabled" boolean DEFAULT false NOT NULL;--> statement-breakpoint
ALTER TABLE "workspaces" ADD COLUMN "installation_id" uuid;--> statement-breakpoint
ALTER TABLE "workspaces" ADD COLUMN "worker_uid" text;--> statement-breakpoint
ALTER TABLE "installations" ADD CONSTRAINT "installations_id_organization_uidx" UNIQUE("id","organization_id");--> statement-breakpoint
ALTER TABLE "workspaces" ADD CONSTRAINT "workspaces_installation_organization_fk" FOREIGN KEY ("installation_id","organization_id") REFERENCES "public"."installations"("id","organization_id") ON DELETE restrict ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "workspaces" ADD CONSTRAINT "workspaces_placement_ck" CHECK (("workspaces"."installation_id" IS NULL AND "workspaces"."worker_uid" IS NULL) OR ("workspaces"."installation_id" IS NOT NULL AND "workspaces"."type" = 'general'));--> statement-breakpoint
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
