package secret

import (
	"context"
	"errors"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// PlaceholderPrefix marks the environment values that a request exchanges for
// a secret. The Agent only ever sees the placeholder.
const PlaceholderPrefix = "agentz:resolve:env:"

// ErrAgentReplaced means another Agent now has the name.
var ErrAgentReplaced = errors.New("the agent was deleted or replaced")

// AgentEnvChange adds and removes secret placeholders by key.
type AgentEnvChange struct {
	Agent types.NamespacedName
	// UID limits the change to one Agent when set.
	UID         types.UID
	Actor       string
	Add, Remove []string
}

// SyncAgentEnv applies change to the Agent's environment. It is safe to repeat.
func SyncAgentEnv(ctx context.Context, reader client.Reader, writer client.Writer, change AgentEnvChange) error {
	if len(change.Add) == 0 && len(change.Remove) == 0 {
		return nil
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		agt := &agentzv1alpha1.Agent{}
		if err := reader.Get(ctx, change.Agent, agt); err != nil {
			return err
		}
		if change.UID != "" && agt.UID != change.UID {
			return ErrAgentReplaced
		}

		env := slices.DeleteFunc(slices.Clone(agt.Spec.Env), func(item corev1.EnvVar) bool {
			return slices.Contains(change.Remove, item.Name)
		})
		for _, key := range slices.Sorted(slices.Values(change.Add)) {
			placeholder := corev1.EnvVar{Name: key, Value: PlaceholderPrefix + key}
			i := slices.IndexFunc(env, func(item corev1.EnvVar) bool { return item.Name == key })
			if i < 0 {
				env = append(env, placeholder)
				continue
			}
			env[i] = placeholder
		}
		if slices.Equal(env, agt.Spec.Env) {
			return nil
		}
		agt.Spec.Env = env
		agt.Spec.LastModifiedByUserID = change.Actor
		return writer.Update(ctx, agt)
	})
}
