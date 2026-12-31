package runtime

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// ProviderConfiguration binds the public settings to the original edit.
type ProviderConfiguration struct {
	Name        string         `json:"name"`
	Generation  int64          `json:"generation"`
	Predecessor string         `json:"predecessor"`
	Digest      string         `json:"digest"`
	Spec        jsontext.Value `json:"spec"`
}

type providerCredentials struct{ scopedTarget }

func parseProviderChange(d custody.Descriptor) (*pb.InferenceWrite, error) {
	var cfg ProviderConfiguration
	if jsonv2.Unmarshal(d.Configuration, &cfg, jsonv2.RejectUnknownMembers(true)) != nil {
		return nil, errInvalidCredential
	}
	complete := len(validation.IsDNS1123Label(cfg.Name)) == 0 && cfg.Generation >= 1 && cfg.Digest != "" && d.Resource.UID != ""
	if !complete {
		return nil, errInvalidCredential
	}
	return &pb.InferenceWrite{
		Kind:     providerKind,
		SpecJson: cfg.Spec,
		Change: &pb.ConfigurationChange{
			Scope:       &pb.ConfigurationScope{ActorId: d.Actor},
			Name:        cfg.Name,
			ResourceId:  d.Resource.ID.String(),
			OperationId: d.Operation.String(),
			Uid:         string(d.Resource.UID),
			Generation:  cfg.Generation,
			Predecessor: cfg.Predecessor,
			Digest:      cfg.Digest,
		},
	}, nil
}

func (p providerCredentials) prefix(d custody.Descriptor) (string, error) {
	w, err := parseProviderChange(d)
	if err != nil {
		return "", err
	}
	return inference.CredentialPath(namespaceOf(d), w.Change.Name, "", ""), nil
}

func (p providerCredentials) bound(ctx context.Context, d custody.Descriptor, w *pb.InferenceWrite) (*api.InferenceProvider, error) {
	var obj api.InferenceProvider
	err := p.Get(ctx, client.ObjectKey{Namespace: namespaceOf(d), Name: w.Change.Name}, &obj)
	if apierrors.IsNotFound(err) {
		return nil, errResourceGone
	}
	if err != nil {
		return nil, err
	}
	same := obj.UID == d.Resource.UID && obj.DeletionTimestamp.IsZero() && obj.Annotations[configuration.ResourceID] == w.Change.ResourceId
	if !same {
		return nil, errResourceGone
	}
	return &obj, nil
}

func (p providerCredentials) record(ctx context.Context, d custody.Descriptor, credential jsontext.Value) (map[string]any, error) {
	w, err := parseProviderChange(d)
	if err != nil {
		return nil, err
	}
	obj, err := p.bound(ctx, d, w)
	if err != nil {
		return nil, err
	}
	edited := obj.Generation == w.Change.Generation && obj.Annotations[configuration.Decision] == w.Change.Predecessor
	if !edited || obj.Spec.CredentialRevision != expectedRevision(d) {
		return nil, errConflict
	}
	var spec api.InferenceProviderSpec
	if json.Unmarshal(w.SpecJson, &spec) != nil {
		return nil, errInvalidCredential
	}
	same := spec.Kind == obj.Spec.Kind && spec.CatalogProvider == obj.Spec.CatalogProvider
	editable := same && !spec.Kind.IsSubscription()
	if !editable || len(inference.ValidateProviderOnTarget(spec, p.destinations)) > 0 {
		return nil, errInvalidCredential
	}
	var values inference.CredentialValues
	if jsonv2.Unmarshal(credential, &values, jsonv2.RejectUnknownMembers(true)) != nil {
		return nil, errInvalidCredential
	}
	data, err := inference.CredentialsForCreate(spec, values)
	if err != nil || len(data) == 0 {
		return nil, errInvalidCredential
	}
	for _, v := range data {
		value, ok := v.(string)
		valid := ok && utf8.RuneCountInString(value) <= maxSecretValue
		if !valid || strings.IndexByte(value, 0) >= 0 {
			return nil, errInvalidCredential
		}
	}
	return data, nil
}

func (p providerCredentials) activate(ctx context.Context, d custody.Descriptor, usable func() error) error {
	w, err := parseProviderChange(d)
	if err != nil {
		return err
	}
	obj, err := p.bound(ctx, d, w)
	if err != nil {
		return err
	}
	server := inferenceServer{
		scopedTarget: p.scopedTarget,
		prepare: func(_ context.Context, obj *api.InferenceProvider) error {
			if obj.Spec.CredentialRevision != expectedRevision(d) {
				return errConflict
			}
			if err := usable(); err != nil {
				return err
			}
			obj.Spec.CredentialRevision = d.Operation.String()
			return nil
		},
	}
	err = configuration.Decide(ctx, p.Target, obj, w.Change, func() error { return server.apply(ctx, obj, w, false) })
	refused := status.Code(err) == codes.Aborted || status.Code(err) == codes.InvalidArgument || apierrors.IsInvalid(err)
	if refused {
		return errConflict
	}
	if apierrors.IsNotFound(err) {
		return errResourceGone
	}
	return err
}

func (p providerCredentials) fence(ctx context.Context, d custody.Descriptor) (bool, error) {
	w, err := parseProviderChange(d)
	if err != nil {
		return false, err
	}
	obj, err := p.bound(ctx, d, w)
	if errors.Is(err, errResourceGone) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = configuration.Decide(ctx, p.Target, obj, w.Change, nil)
	if err == nil {
		return obj.Spec.CredentialRevision == d.Operation.String(), nil
	}
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if status.Code(err) != codes.Aborted {
		return false, err
	}
	if obj.UID == d.Resource.UID && configuration.Staged(obj) {
		return false, configuration.Delete(ctx, p.Target, obj)
	}
	return obj.UID == d.Resource.UID && obj.Spec.CredentialRevision == d.Operation.String(), nil
}

func (p providerCredentials) remove(ctx context.Context, d custody.Descriptor) (bool, error) {
	w, err := parseProviderChange(d)
	if err != nil {
		return false, err
	}
	var obj api.InferenceProvider
	err = p.Get(ctx, client.ObjectKey{Namespace: namespaceOf(d), Name: w.Change.Name}, &obj)
	if apierrors.IsNotFound(err) || err == nil && obj.UID != d.Resource.UID {
		return true, nil
	}
	if err != nil || !obj.DeletionTimestamp.IsZero() {
		return false, err
	}
	bound := obj.Spec.CredentialRevision == d.Operation.String() && obj.Annotations[configuration.ResourceID] == w.Change.ResourceId
	if !bound {
		return false, errConflict
	}
	return false, configuration.Delete(ctx, p.Target, &obj)
}
