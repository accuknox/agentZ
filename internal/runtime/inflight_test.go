package runtime

import (
	"io"
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// podAnswers serves an agent's sessions on port 4096 and its browser's
// activity on port 4098.
type podAnswers struct {
	sessions string
	status   int
	activity string
	refused  string
}

// RoundTrip answers as the pod would.
func (p *podAnswers) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := http.StatusOK, `{"data":`+p.sessions+`}`
	if r.URL.Port() == "4098" {
		status, body = p.status, p.activity
		forwarded := r.Header.Get("X-Browser-Viewer") + r.Header.Get("X-Browser-Caller") + r.URL.RawQuery
		if r.Header.Get("Authorization") != "Bearer synthetic-gateway" || r.URL.Path != "/activity" || forwarded != "" {
			p.refused = r.Method + " " + r.URL.String()
		}
	}
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}, nil
}

type inFlightCase struct {
	pod      podAnswers
	disabled bool
	asleep   bool
	unowned  bool
	inFlight bool
	fails    bool
}

// TestInFlight checks that a failed browser probe cannot put a busy agent to sleep.
func TestInFlight(t *testing.T) {
	const idle, busy = `{"in_flight":false}`, `{"in_flight":true}`
	active := podAnswers{sessions: "{}", status: 200, activity: busy}
	turn := podAnswers{sessions: `{"ses":{"type":"running"}}`, status: 500}
	cases := map[string]inFlightCase{
		"browser busy":     {pod: active, inFlight: true},
		"browser idle":     {pod: podAnswers{sessions: "{}", status: 200, activity: idle}},
		"turn":             {pod: turn, inFlight: true},
		"no browser":       {pod: podAnswers{sessions: "{}", status: 500}, disabled: true},
		"access refused":   {pod: podAnswers{sessions: "{}", status: 401}, fails: true},
		"failing browser":  {pod: podAnswers{sessions: "{}", status: 409, activity: "{}"}, fails: true},
		"malformed answer": {pod: podAnswers{sessions: "{}", status: 200, activity: "ok"}, fails: true},
		"asleep":           {pod: active, asleep: true, fails: true},
		"foreign secret":   {pod: active, unowned: true, fails: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			agent := fileAgent()
			agent.Spec.Browser.Enabled = !tc.disabled
			if tc.asleep {
				agent.Status.Conditions[0].Status = metav1.ConditionFalse
			}
			owner := metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))
			secret := func(suffix, key, value string) *corev1.Secret {
				return &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Namespace:       agent.Namespace,
						Name:            agent.Name + suffix,
						OwnerReferences: []metav1.OwnerReference{*owner},
					},
					Data: map[string][]byte{key: []byte(value)},
				}
			}
			browser := secret(api.BrowserSecretSuffix, api.BrowserGatewayTokenKey, "synthetic-gateway")
			if tc.unowned {
				browser.OwnerReferences = nil
			}
			openCode := secret(api.OpenCodeSecretSuffix, api.OpenCodePasswordKey, "synthetic")
			f := newAgentFixture(t, 5, agent, browser, openCode)
			transport := nativeTransport
			nativeTransport = &http.Transport{}
			nativeTransport.RegisterProtocol("http", &tc.pod)
			defer func() { nativeTransport = transport }()

			got, err := InFlight(t.Context(), f.client, agent)
			if got != tc.inFlight || (err != nil) != tc.fails {
				t.Fatalf("in flight = %t, %v, want %t and failure %t", got, err, tc.inFlight, tc.fails)
			}
			if tc.pod.refused != "" {
				t.Fatalf("unexpected browser request %s", tc.pod.refused)
			}
		})
	}
}
