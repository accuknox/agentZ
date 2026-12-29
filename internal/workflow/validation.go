package workflow

import (
	"context"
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

// Definitions resolves the active workflow with a live read and loads its immutable contents.
type Definitions struct {
	Reader client.Reader
	Read   ReadRevision
}

// Published pairs a graph with the identity read before fetching its contents.
type Published struct {
	*gatewayapi.Workflow
	Key Revision
}

// Load resolves the active revision unless an evaluation already pinned one.
func (d Definitions) Load(ctx context.Context, key Revision, gk schema.GroupKind, name string, path *field.Path) (Published, error) {
	current, err := ActiveDefinition(ctx, d.Reader, key.Namespace, key.Agent, key.Workflow)
	if apierrors.IsNotFound(err) {
		fields := field.ErrorList{field.Invalid(path, key.Workflow, "referenced workflow was not found")}
		return Published{}, apierrors.NewInvalid(gk, name, fields)
	}
	if err != nil {
		return Published{}, apierrors.NewInternalError(fmt.Errorf("get workflow: %w", err))
	}
	if key.UID != "" && key.UID != string(current.UID) {
		fields := field.ErrorList{field.Invalid(path, key.Workflow, "referenced workflow was replaced")}
		return Published{}, apierrors.NewInvalid(gk, name, fields)
	}
	key.UID = string(current.UID)
	if key.ID == "" {
		key.ID = current.Spec.Revision
	}
	graph, err := d.Read(ctx, key)
	if err != nil {
		return Published{}, apierrors.NewInternalError(fmt.Errorf("get workflow revision: %w", err))
	}
	return Published{Workflow: graph, Key: key}, nil
}

// ActiveDefinition reads the revision of a workflow that new runs on this
// cluster use. A workflow still being created or deleted is not found.
func ActiveDefinition(ctx context.Context, reader client.Reader, ns, agent, workflow string) (*agentzv1alpha1.Workflow, error) {
	definition := &agentzv1alpha1.Workflow{}
	key := client.ObjectKey{
		Namespace: ns,
		Name:      agentzv1alpha1.WorkflowName(agent, workflow),
	}
	if err := reader.Get(ctx, key, definition); err != nil {
		return nil, err
	}
	if definition.Spec.AgentName != agent || definition.Spec.WorkflowName != workflow || !configuration.Live(definition) {
		return nil, apierrors.NewNotFound(agentzv1alpha1.Resource("workflows"), key.Name)
	}
	return definition, nil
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
