package enrollment

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var testDomain = spiffeid.RequireTrustDomainFromString("agentz.test")

func TestParseWorkerID(t *testing.T) {
	installation, enrollment := uuid.New(), uuid.New()
	valid := WorkerID(testDomain, installation, enrollment)
	gotInstallation, gotEnrollment, err := ParseWorkerID(valid)
	if err != nil || gotInstallation != installation || gotEnrollment != enrollment {
		t.Fatalf("ParseWorkerID(%s) = %s, %s, %v", valid, gotInstallation, gotEnrollment, err)
	}

	ids := []spiffeid.ID{
		GatewayID(testDomain),
		spiffeid.RequireFromPath(testDomain, "/installation/"+installation.String()),
		spiffeid.RequireFromPath(testDomain, valid.Path()+"/extra"),
		spiffeid.RequireFromPath(testDomain, "/installation/"+installation.String()+"/enrollment/"+strings.ToUpper(enrollment.String())),
	}
	for _, id := range ids {
		if _, _, err := ParseWorkerID(id); err == nil {
			t.Errorf("ParseWorkerID(%s) succeeded", id)
		}
	}
}

func TestJoin(t *testing.T) {
	clusterUID := uuid.New()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&agentzv1alpha1.Installation{
			ObjectMeta: metav1.ObjectMeta{Name: agentzv1alpha1.InstallationName},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: metav1.NamespaceSystem,
				UID:  types.UID(clusterUID.String()),
			},
		},
	).Build()

	dir := t.TempDir()
	cfg := JoinConfig{
		InvitationFile: filepath.Join(dir, "invitation"),
		IdentityDir:    filepath.Join(dir, "identity"),
		OutputDir:      dir,
		SocketPath:     "/run/agent.sock",
	}
	join := func(invitation Invitation) error {
		encoded, err := invitation.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg.InvitationFile, []byte(encoded+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return Join(t.Context(), kube, cfg)
	}
	invitation := Invitation{
		OrganizationID: "organization",
		InstallationID: uuid.New(),
		EnrollmentID:   uuid.New(),
		TrustDomain:    testDomain,
		TrustBundle:    testBundle(t),
		SPIREAddress:   "spire.example.com:443",
		GatewayAddress: "gateway.example.com:443",
		JoinToken:      "secret-token",
	}
	// A pod restart repeats the join with the invitation it already used.
	for range 2 {
		if err := join(invitation); err != nil {
			t.Fatal(err)
		}
	}
	connection, err := ReadConnection(filepath.Join(dir, "connection.json"))
	want := Connection{
		GatewayAddress: "gateway.example.com:443",
		GatewayID:      GatewayID(testDomain),
		ClusterUID:     clusterUID,
	}
	if err != nil || connection != want {
		t.Fatalf("connection = %+v, %v, want %+v", connection, err, want)
	}
	info, err := os.Stat(filepath.Join(dir, "join-token"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("join token mode = %v, %v", info, err)
	}

	rejoin := invitation
	rejoin.EnrollmentID = uuid.New()
	if err := join(rejoin); err != nil {
		t.Fatalf("rejoin: %v", err)
	}
	for _, id := range []uuid.UUID{invitation.EnrollmentID, rejoin.EnrollmentID} {
		if _, err := os.Stat(filepath.Join(cfg.IdentityDir, id.String())); err != nil {
			t.Errorf("identity directory: %v", err)
		}
	}

	foreign := rejoin
	foreign.InstallationID = uuid.New()
	if err := join(foreign); err == nil || !strings.Contains(err.Error(), invitation.InstallationID.String()) {
		t.Errorf("join for another installation = %v", err)
	}
	foreign = rejoin
	foreign.OrganizationID = "other"
	if err := join(foreign); err == nil {
		t.Error("another organization claimed the cluster")
	}
}

func testBundle(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	pem, err := x509bundle.FromX509Authorities(testDomain, []*x509.Certificate{cert}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return string(pem)
}
