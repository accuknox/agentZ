package agentexec

import (
	"context"
	"errors"

	"golang.org/x/sync/errgroup"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/workflow"
)

// ErrPreviousRun requires explicit confirmation to resume a failed turn.
var ErrPreviousRun = errors.New("the previous run stopped with an error")

// Ready checks for pending interaction, active work and native recovery.
func (l Local) Ready(ctx context.Context, target Target, queue, checkSession bool) (bool, error) {
	client, err := l.client(ctx, target)
	if err != nil {
		return false, err
	}
	return Ready(ctx, client, target.Agent, target.Session, queue, checkSession)
}

// Ready checks the native session using an already resolved client.
func Ready(ctx context.Context, client gatewayapi.ClientWithResponsesInterface, agent, id string, queue, checkSession bool) (bool, error) {
	var pendingPermissions, pendingForms, running bool
	var session *gatewayapi.SessionGetResp
	checks, checkCtx := errgroup.WithContext(ctx)
	checks.Go(func() error {
		permissions, err := client.SessionPermissionListWithResponse(checkCtx, agent, id)
		if err != nil {
			return err
		}
		if permissions.JSON200 == nil {
			return errors.New("could not read pending permissions")
		}
		pendingPermissions = len(permissions.JSON200.Data) > 0
		return nil
	})
	checks.Go(func() error {
		forms, err := client.SessionFormListWithResponse(checkCtx, agent, id)
		if err != nil {
			return err
		}
		if forms.JSON200 == nil {
			return errors.New("could not read pending questions")
		}
		pendingForms = len(forms.JSON200.Data) > 0
		return nil
	})
	if queue {
		checks.Go(func() error {
			status, err := client.SessionActiveWithResponse(checkCtx, agent)
			if err != nil {
				return err
			}
			if status.JSON200 == nil {
				return errors.New("could not read agent status")
			}
			_, running = status.JSON200.Data[id]
			return nil
		})
	}
	if queue || checkSession {
		checks.Go(func() error {
			var err error
			session, err = client.SessionGetWithResponse(checkCtx, agent, id)
			return err
		})
	}
	if err := checks.Wait(); err != nil {
		return false, err
	}
	if session != nil && session.JSON200 == nil {
		if session.JSON404 != nil {
			return false, workflow.ErrSessionNotFound
		}
		return false, errors.New("could not verify the previous turn")
	}
	if pendingPermissions || pendingForms || running {
		return false, nil
	}
	if queue {
		// OpenCode resumes a turn an agent restart cut short.
		if workflow.SessionBusy(session.JSON200.Data) {
			return false, nil
		}
		outcome := session.JSON200.Data.Outcome
		failed := outcome != nil && *outcome == gatewayapi.OpencodeSessionInfoOutcomeFailed
		if failed {
			return true, ErrPreviousRun
		}
	}
	return true, nil
}
