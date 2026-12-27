ALTER TABLE "application_guardrails" DROP CONSTRAINT "application_guardrails_pkey";--> statement-breakpoint
ALTER TABLE "application_guardrails" ADD COLUMN "installation_id" uuid;--> statement-breakpoint
ALTER TABLE "application_guardrails" ADD CONSTRAINT "application_guardrails_installation_id_installations_id_fk" FOREIGN KEY ("installation_id") REFERENCES "public"."installations"("id") ON DELETE restrict ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "application_guardrails" ADD CONSTRAINT "application_guardrails_target" UNIQUE NULLS NOT DISTINCT("client_id","installation_id");