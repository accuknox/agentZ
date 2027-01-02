package runtime

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	secretstore "github.com/accuknox/agentz/internal/secret"
	"github.com/accuknox/agentz/internal/sinjector"
	secretwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// maxSecretValue matches SecretValue in the public API.
const maxSecretValue = 49152

type agentSecrets struct {
	runtimepb.UnimplementedAgentSecretsServer
	client       client.Client
	reader       client.Reader
	destinations networkpolicy.Destinations
}

func newAgentSecrets(cfg Config) *agentSecrets {
	return &agentSecrets{
		client:       cfg.Client,
		reader:       cfg.APIReader,
		destinations: cfg.Destinations,
	}
}

// Reserve creates an inactive secret and binds its UID to the reservation.
func (a *agentSecrets) Reserve(ctx context.Context, req *runtimepb.ReserveAgentSecretRequest) (*runtimepb.ReserveAgentSecretResponse, error) {
	workspace, err := ReadyWorkspace(ctx, a.reader, req.GetWorkspace())
	if err != nil {
		return nil, unknownOutcome(ctx, "read workspace", err)
	}
	if _, err := parseUUID(req.GetResourceId()); err != nil {
		return nil, err
	}
	agent, err := a.agent(ctx, workspace.Name, req.GetAgent(), types.UID(req.GetAgentUid()))
	if errors.Is(err, errResourceGone) {
		return nil, status.Error(codes.NotFound, "The agent was deleted or replaced")
	}
	if err != nil {
		return nil, unknownOutcome(ctx, "read agent", err)
	}

	secret := &agentzv1alpha1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        secretstore.ObjectName(agent.UID, req.GetKey()),
			Namespace:   workspace.Name,
			Annotations: map[string]string{configuration.ResourceID: req.ResourceId},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
				Kind:       "Agent",
				Name:       agent.Name,
				UID:        agent.UID,
			}},
		},
		Spec: agentzv1alpha1.SecretSpec{
			ResourceAudit: agentzv1alpha1.ResourceAudit{
				CreatedByUserID:      req.GetActorId(),
				LastModifiedByUserID: req.GetActorId(),
			},
			AgentRef: agentzv1alpha1.SecretAgentRef{Name: agent.Name},
			Type:     agentzv1alpha1.SecretTypeStatic,
			Key:      req.GetKey(),
			Hosts:    req.GetHosts(),
		},
	}
	if len(req.OauthJson) > 0 {
		var signIn secretstore.OAuthConfiguration
		err := jsonv2.Unmarshal(req.OauthJson, &signIn, jsonv2.RejectUnknownMembers(true))
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "The secret's OAuth settings are invalid")
		}
		secret.Spec.Type, secret.Spec.OAuth = agentzv1alpha1.SecretTypeOAuth, signIn.Spec()
	}
	if req.GetLogin() {
		secret.Spec.Type = agentzv1alpha1.SecretTypeLogin
	}
	secretwebhook.ApplyDefaults(&secret.Spec, a.destinations)
	if err := secretwebhook.Validate(secret, a.destinations); err != nil {
		return nil, status.Error(codes.InvalidArgument, "This cluster does not accept the secret's name or hosts")
	}
	spec := secret.Spec
	err = a.client.Create(ctx, secret)
	if apierrors.IsAlreadyExists(err) {
		if err := a.reader.Get(ctx, client.ObjectKeyFromObject(secret), secret); err != nil {
			return nil, unknownOutcome(ctx, "read reserved secret", err)
		}
		repeated := secret.DeletionTimestamp.IsZero() && secret.Annotations[configuration.ResourceID] == req.ResourceId &&
			apiequality.Semantic.DeepEqual(secret.Spec, spec)
		if !repeated {
			return &runtimepb.ReserveAgentSecretResponse{}, nil
		}
		err = nil
	}
	if err != nil {
		return nil, unknownOutcome(ctx, "reserve secret", err)
	}
	return &runtimepb.ReserveAgentSecretResponse{
		Uid:                 string(secret.UID),
		Sandbox:             agent.Spec.SandboxRef.Name,
		OrganizationSandbox: agent.Spec.SandboxRef.Scope == agentzv1alpha1.ResourceScopeOrganisation,
	}, nil
}

// List reports which credential each of an Agent's secrets uses.
func (a *agentSecrets) List(ctx context.Context, req *runtimepb.ListAgentSecretsRequest) (*runtimepb.ListAgentSecretsResponse, error) {
	workspace, err := ReadyWorkspace(ctx, a.reader, req.GetWorkspace())
	if err != nil {
		return nil, unknownOutcome(ctx, "read workspace", err)
	}
	var secrets agentzv1alpha1.SecretList
	if err := a.client.List(ctx, &secrets, client.InNamespace(workspace.Name)); err != nil {
		return nil, unknownOutcome(ctx, "list secrets", err)
	}
	response := &runtimepb.ListAgentSecretsResponse{}
	for _, secret := range secrets.Items {
		if secret.Spec.AgentRef.Name != req.GetAgent() || !secret.DeletionTimestamp.IsZero() {
			continue
		}
		state := secret.Status.State
		observed := secret.Status.ObservedGeneration == secret.Generation && secret.Status.RuntimeRef != nil &&
			secret.Status.RuntimeRef.Path == secretstore.SecretPath(&secret, secret.Spec.Revision)
		if !observed {
			state = agentzv1alpha1.SecretStateAccepted
		}
		response.Secrets = append(response.Secrets, &runtimepb.AgentSecretStatus{
			ResourceId: secret.Annotations[configuration.ResourceID],
			Uid:        string(secret.UID),
			Revision:   secret.Spec.Revision,
			State:      string(state),
			Reason:     secretstore.ActiveReason(secret.Status),
		})
	}
	return response, nil
}

func (a *agentSecrets) prefix(d custody.Descriptor) (string, error) {
	cfg, err := secretstore.ParseConfiguration(d.Configuration)
	if err != nil {
		return "", err
	}
	if d.Workspace == "" || strings.ContainsAny(cfg.Agent+cfg.Key, "/") {
		return "", errors.New("agent secret has no valid path")
	}
	return secretstore.SecretPrefix(namespaceOf(d), cfg.Agent, cfg.Key), nil
}

func (a *agentSecrets) record(ctx context.Context, d custody.Descriptor, credential jsontext.Value) (map[string]any, error) {
	cfg, err := secretstore.ParseConfiguration(d.Configuration)
	if err != nil {
		return nil, err
	}
	if cfg.Login {
		var login secretstore.LoginCredential
		err := jsonv2.Unmarshal(credential, &login, jsonv2.RejectUnknownMembers(true))
		if err != nil || login.Validate() != nil {
			return nil, errInvalidCredential
		}
		secret, err := a.expected(ctx, d, agentzv1alpha1.SecretTypeLogin)
		if err != nil {
			return nil, err
		}
		return secretstore.RecordData(secretstore.LoginRecord{
			Type:            agentzv1alpha1.SecretTypeLogin,
			SecretName:      secret.Name,
			Hosts:           secret.Spec.Hosts,
			LoginCredential: login,
			UpdatedAt:       time.Now().UTC(),
		})
	}
	var static secretstore.StaticCredential
	if err := jsonv2.Unmarshal(credential, &static, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, errInvalidCredential
	}
	valid := strings.TrimSpace(static.Value) != "" && utf8.RuneCountInString(static.Value) <= maxSecretValue &&
		sinjector.ValidateSecretValue(static.Value) == nil
	if !valid {
		return nil, errInvalidCredential
	}
	secret, err := a.expected(ctx, d, agentzv1alpha1.SecretTypeStatic)
	if err != nil {
		return nil, err
	}
	return secretstore.RecordData(secretstore.StaticRecord{
		Type:       agentzv1alpha1.SecretTypeStatic,
		SecretName: secret.Name,
		Hosts:      secret.Spec.Hosts,
		Value:      static.Value,
		UpdatedAt:  time.Now().UTC(),
	})
}

// expected returns the secret d was issued for if it still has the type and
// revision that d expects.
func (a *agentSecrets) expected(ctx context.Context, d custody.Descriptor, kind agentzv1alpha1.SecretType) (*agentzv1alpha1.Secret, error) {
	secret, err := a.bound(ctx, d)
	if err != nil {
		return nil, err
	}
	if secret.Spec.Type != kind {
		return nil, errInvalidCredential
	}
	if secret.Spec.Revision != expectedRevision(d) {
		return nil, errConflict
	}
	return secret, nil
}

func (a *agentSecrets) activate(ctx context.Context, d custody.Descriptor, usable func() error) error {
	cfg, err := secretstore.ParseConfiguration(d.Configuration)
	if err != nil {
		return err
	}
	revision := d.Operation.String()
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		secret, err := a.bound(ctx, d)
		if err != nil || secret.Spec.Revision == revision {
			return err
		}
		closed := secret.Annotations[configuration.Decision] == closedDecision(d)
		if closed || secret.Spec.Revision != expectedRevision(d) {
			return errConflict
		}
		if err := usable(); err != nil {
			return err
		}
		if secret.Spec.Revision != "" {
			secret.Spec.SupersededRevisions = append(secret.Spec.SupersededRevisions, secret.Spec.Revision)
		}
		// Until now there was nothing stored to clean up.
		controllerutil.AddFinalizer(secret, agentzv1alpha1.SecretFinalizer)
		secret.Spec.Revision = revision
		secret.Spec.LastModifiedByUserID = d.Actor
		return a.client.Update(ctx, secret)
	})
	if err != nil {
		return err
	}
	return a.syncEnv(ctx, d, cfg, []string{cfg.Key}, nil)
}

func (a *agentSecrets) fence(ctx context.Context, d custody.Descriptor) (bool, error) {
	var active bool
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		secret, err := a.bound(ctx, d)
		if errors.Is(err, errResourceGone) {
			return nil
		}
		if err != nil {
			return err
		}
		if active = secret.Spec.Revision == d.Operation.String(); active {
			return nil
		}
		if d.Purpose == custody.PurposeCreate {
			return configuration.Delete(ctx, a.client, secret)
		}
		// The write conflicts with an activation that has already read secret.
		if secret.Annotations[configuration.Decision] == closedDecision(d) {
			return nil
		}
		secret.Annotations[configuration.Decision] = closedDecision(d)
		return a.client.Update(ctx, secret)
	})
	return active, err
}

func (a *agentSecrets) remove(ctx context.Context, d custody.Descriptor) (bool, error) {
	cfg, err := secretstore.ParseConfiguration(d.Configuration)
	if err != nil {
		return false, err
	}
	secret := &agentzv1alpha1.Secret{}
	key := client.ObjectKey{
		Namespace: namespaceOf(d),
		Name:      secretstore.ObjectName(cfg.AgentUID, cfg.Key),
	}
	err = a.reader.Get(ctx, key, secret)
	if client.IgnoreNotFound(err) != nil {
		return false, err
	}
	gone := err != nil || secret.UID != d.Resource.UID
	if !gone && secret.DeletionTimestamp.IsZero() {
		// Injection stops as soon as deletion starts.
		err := a.client.Delete(ctx, secret, client.Preconditions{UID: &secret.UID})
		if client.IgnoreNotFound(err) != nil {
			return false, err
		}
	}
	err = a.syncEnv(ctx, d, cfg, nil, []string{cfg.Key})
	if errors.Is(err, errResourceGone) {
		err = nil
	}
	return gone, err
}

func (a *agentSecrets) syncEnv(ctx context.Context, d custody.Descriptor, cfg secretstore.Configuration, add, remove []string) error {
	if cfg.Login {
		return nil
	}
	err := secretstore.SyncAgentEnv(ctx, a.reader, a.client, secretstore.AgentEnvChange{
		Agent:  types.NamespacedName{Namespace: namespaceOf(d), Name: cfg.Agent},
		UID:    cfg.AgentUID,
		Actor:  d.Actor,
		Add:    add,
		Remove: remove,
	})
	if apierrors.IsNotFound(err) || errors.Is(err, secretstore.ErrAgentReplaced) {
		return errResourceGone
	}
	return err
}

// bound returns the exact secret d was issued for.
func (a *agentSecrets) bound(ctx context.Context, d custody.Descriptor) (*agentzv1alpha1.Secret, error) {
	cfg, err := secretstore.ParseConfiguration(d.Configuration)
	if err != nil {
		return nil, err
	}
	secret := &agentzv1alpha1.Secret{}
	key := client.ObjectKey{
		Namespace: namespaceOf(d),
		Name:      secretstore.ObjectName(cfg.AgentUID, cfg.Key),
	}
	err = a.reader.Get(ctx, key, secret)
	if apierrors.IsNotFound(err) {
		return nil, errResourceGone
	}
	if err != nil {
		return nil, err
	}
	same := secret.UID == d.Resource.UID && secret.DeletionTimestamp.IsZero() &&
		secret.Annotations[configuration.ResourceID] == d.Resource.ID.String() &&
		slices.Equal(secret.Spec.Hosts, cfg.Hosts)
	if !same {
		return nil, errResourceGone
	}
	return secret, nil
}

func (a *agentSecrets) agent(ctx context.Context, namespace, name string, uid types.UID) (*agentzv1alpha1.Agent, error) {
	agent := &agentzv1alpha1.Agent{}
	err := a.reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, agent)
	replaced := err == nil && (agent.UID != uid || !agent.DeletionTimestamp.IsZero())
	if apierrors.IsNotFound(err) || replaced {
		return nil, errResourceGone
	}
	return agent, err
}

func namespaceOf(d custody.Descriptor) string {
	if d.Workspace == "" {
		return agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, d.Organization)
	}
	return agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, d.Workspace)
}

func expectedRevision(d custody.Descriptor) string {
	if d.Purpose == custody.PurposeCreate {
		return ""
	}
	return d.ExpectedRevision.String()
}

func closedDecision(d custody.Descriptor) string { return "-" + d.Operation.String() }

func parseUUID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return id, status.Error(codes.InvalidArgument, "an identifier is invalid")
	}
	return id, nil
}
