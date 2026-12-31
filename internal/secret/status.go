package secret

import (
	"fmt"
	"net/url"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// SetCondition applies one active Secret condition and clears the others.
func SetCondition(status *agentzv1alpha1.SecretStatus, cond metav1.Condition) {
	status.SetCondition(cond)
	condTypes := []string{
		agentzv1alpha1.SecretConditionAccepted,
		agentzv1alpha1.SecretConditionReady,
		agentzv1alpha1.SecretConditionDegraded,
	}
	for _, typ := range condTypes {
		if typ == cond.Type {
			continue
		}
		status.SetCondition(metav1.Condition{
			Type:               typ,
			Status:             metav1.ConditionFalse,
			Reason:             cond.Reason,
			Message:            cond.Message,
			ObservedGeneration: cond.ObservedGeneration,
		})
	}
}

// TokenHostMessage says how to let an OAuth token be renewed.
func TokenHostMessage(tokenEndpoint string) string {
	host := "the provider's token host"
	if parsed, err := url.Parse(tokenEndpoint); err == nil && parsed.Hostname() != "" {
		host = parsed.Hostname()
	}
	return fmt.Sprintf("This sign-in cannot be renewed because the sandbox does not allow %s. Add it to the sandbox's allowed hosts.", host)
}

// ActiveReason returns why the Secret is in its current state.
func ActiveReason(status agentzv1alpha1.SecretStatus) string {
	for _, cond := range status.Conditions {
		if cond.Status == metav1.ConditionTrue && cond.Type == string(status.State) {
			return cond.Reason
		}
	}
	return ""
}
