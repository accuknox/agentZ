package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gwreq"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var workflowScheduleParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// ValidateCronSchedule rejects schedules Kubernetes CronJobs will not accept.
func ValidateCronSchedule(schedule string) error {
	_, err := workflowScheduleParser.Parse(schedule)
	if err != nil {
		return fmt.Errorf("invalid cron schedule: %w", err)
	}
	return nil
}

// ValidateTimeZone rejects time zone names Kubernetes will not resolve.
func ValidateTimeZone(name string) error {
	if name == "" {
		return nil
	}

	if name == "Local" {
		return errors.New("invalid time zone: Local is this server's zone, so give an IANA name such as Asia/Kolkata")
	}
	_, err := time.LoadLocation(name)
	if err != nil {
		return fmt.Errorf("invalid time zone: %w", err)
	}
	return nil
}

// Definitions loads the workflows that admission validates and freezes. It
// reports failures as admission errors on path.
type Definitions interface {
	Load(ctx context.Context, ns string, gk schema.GroupKind, name, agent, workflow string, path *field.Path) (Published, error)
}

// Published is a workflow as new runs execute it.
type Published struct {
	*gatewayapi.Workflow
	// Revision is empty for a workflow the control plane runs itself.
	Revision string
}

// GatewayDefinitions reads saved workflows through the gateway.
type GatewayDefinitions struct {
	Client    *gatewayapi.ClientWithResponses
	TokenPath string
}

// Load implements Definitions.
func (d GatewayDefinitions) Load(ctx context.Context, ns string, gk schema.GroupKind, name, agent, workflow string, path *field.Path) (Published, error) {
	resp, err := d.Client.GetWorkflowWithResponse(ctx, agent, workflow, gwreq.RequestEditor(d.TokenPath, ns))
	if err != nil {
		err = fmt.Errorf("get workflow definition: %w", err)
		return Published{}, apierrors.NewInvalid(gk, name, field.ErrorList{field.InternalError(path, err)})
	}

	if resp.JSON200 == nil {
		message := "referenced workflow could not be loaded"
		if resp.JSON403 != nil {
			message = resp.JSON403.Message
		}
		if resp.JSON404 != nil {
			message = "referenced workflow was not found"
		}
		if resp.JSON400 != nil && resp.JSON400.Message != "" {
			message = resp.JSON400.Message
		}
		if resp.JSON500 != nil && resp.JSON500.Message != "" {
			message = resp.JSON500.Message
		}

		fields := field.ErrorList{field.Invalid(path, workflow, message)}
		return Published{}, apierrors.NewInvalid(gk, name, fields)
	}

	return Published{Workflow: resp.JSON200}, nil
}

// LocalDefinitions reads the workflows published to this cluster, so work
// starts without the control plane. Reader must not lag behind publications.
type LocalDefinitions struct{ Reader client.Reader }

// Load implements Definitions.
func (d LocalDefinitions) Load(ctx context.Context, ns string, gk schema.GroupKind, name, agent, workflow string, path *field.Path) (Published, error) {
	published, err := ActiveDefinition(ctx, d.Reader, ns, agent, workflow)
	if apierrors.IsNotFound(err) {
		fields := field.ErrorList{field.Invalid(path, workflow, "referenced workflow was not found")}
		return Published{}, apierrors.NewInvalid(gk, name, fields)
	}
	if err != nil {
		// Invalid would reject the request for good; this one can be retried.
		return Published{}, apierrors.NewInternalError(fmt.Errorf("get published workflow: %w", err))
	}
	return DecodeDefinition(published)
}

// ActiveDefinition reads the revision of a workflow that new runs on this
// cluster use. A workflow still being created or deleted is not found.
func ActiveDefinition(ctx context.Context, reader client.Reader, ns, agent, workflow string) (*agentzv1alpha1.WorkflowDefinition, error) {
	definition := &agentzv1alpha1.WorkflowDefinition{}
	key := client.ObjectKey{
		Namespace: ns,
		Name:      agentzv1alpha1.WorkflowDefinitionName(agent, workflow),
	}
	if err := reader.Get(ctx, key, definition); err != nil {
		return nil, err
	}
	if !configuration.Live(definition) {
		return nil, apierrors.NewNotFound(agentzv1alpha1.Resource("workflowdefinitions"), key.Name)
	}
	return definition, nil
}

// DecodeDefinition decodes the revision a cluster runs.
func DecodeDefinition(definition *agentzv1alpha1.WorkflowDefinition) (Published, error) {
	published := Published{Workflow: &gatewayapi.Workflow{}, Revision: definition.Spec.Revision}
	if err := json.Unmarshal(definition.Spec.Definition.Raw, published.Workflow); err != nil {
		return Published{}, fmt.Errorf("decode workflow %s: %w", definition.Name, err)
	}
	return published, nil
}

// ValidateWorkflowInputs checks inputs against the supplied definition so frozen
// runs and live workflow callers share the same admission errors.
func ValidateWorkflowInputs(definition *gatewayapi.Workflow, gk schema.GroupKind, name string, raw []byte, path *field.Path) error {
	issues, err := ValidateValues(raw, definition.Inputs, definition.ArbitraryJson, path.String())
	if err != nil {
		fields := field.ErrorList{
			field.InternalError(path, fmt.Errorf("validate workflow inputs: %w", err)),
		}
		return apierrors.NewInvalid(gk, name, fields)
	}
	if len(issues) == 0 {
		return nil
	}

	fields := make(field.ErrorList, 0, len(issues))
	for _, issue := range issues {
		fields = append(fields, field.Invalid(childPath(path, issue.Field), nil, issue.Message))
	}
	return apierrors.NewInvalid(gk, name, fields)
}

func childPath(base *field.Path, fullField string) *field.Path {
	relative := strings.TrimPrefix(fullField, base.String())
	relative = strings.TrimPrefix(relative, ".")
	if relative == "" {
		return base
	}

	next := base
	for part := range strings.SplitSeq(relative, ".") {
		next = next.Child(part)
	}
	return next
}
