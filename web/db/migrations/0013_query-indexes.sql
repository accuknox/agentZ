CREATE INDEX "agent_owners_organization_owner_idx" ON "agent_owners" USING btree ("organization_id","owner_user_id");--> statement-breakpoint
CREATE INDEX "agent_shares_target_user_idx" ON "agent_shares" USING btree ("target_user_id","organization_id","agent_name") WHERE "agent_shares"."target_user_id" IS NOT NULL;--> statement-breakpoint
CREATE INDEX "agent_shares_target_team_idx" ON "agent_shares" USING btree ("target_team_id","organization_id","agent_name") WHERE "agent_shares"."target_team_id" IS NOT NULL;--> statement-breakpoint
CREATE INDEX "coding_threads_worktree_idx" ON "coding_threads" USING btree ("worktree_id");--> statement-breakpoint
CREATE INDEX "event_trail_events_organization_actor_created_idx" ON "event_trail_events" USING btree ("organization_id","actor_id","created_at","id");--> statement-breakpoint
CREATE INDEX "invitation_roles_role_organization_idx" ON "invitation_roles" USING btree ("role_id","organization_id");--> statement-breakpoint
CREATE INDEX "member_roles_role_organization_idx" ON "member_roles" USING btree ("role_id","organization_id");--> statement-breakpoint
CREATE INDEX "team_roles_role_organization_idx" ON "team_roles" USING btree ("role_id","organization_id");