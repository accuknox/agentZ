package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/sinjector"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const browserAgentTokenKey = "token"

func (r *Reconciler) reconcileBrowser(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	if !agt.Spec.Browser.Enabled {
		return nil
	}
	if r.Config.BrowserImage == "" {
		return errors.New("browser image is not configured")
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Name + agentzv1alpha1.BrowserSecretSuffix,
			Namespace: agt.Namespace,
		},
	}
	_, err := controllerutil.CreateOrPatch(ctx, r.Client, secret, func() error {
		if secret.ResourceVersion != "" && !metav1.IsControlledBy(secret, agt) {
			return fmt.Errorf("secret %q already exists and is not controlled by this Agent", secret.Name)
		}
		if secret.Data == nil {
			secret.Data = make(map[string][]byte, 3)
		}
		keys := []string{
			browserAgentTokenKey,
			agentzv1alpha1.BrowserGatewayTokenKey,
			agentzv1alpha1.BrowserLoginTokenKey,
		}
		for _, key := range keys {
			if len(secret.Data[key]) != 0 {
				continue
			}
			var token [32]byte
			if _, err := rand.Read(token[:]); err != nil {
				return err
			}
			secret.Data[key] = hex.AppendEncode(nil, token[:])
		}
		return ctrl.SetControllerReference(agt, secret, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("reconcile browser credential: %w", err)
	}
	return nil
}

func (r *Reconciler) addBrowser(agt *agentzv1alpha1.Agent, pod *corev1.PodSpec) {
	_, caMount := r.sinjectorCA()
	const authVolume = "browser-auth"
	const agentAuthVolume = "browser-agent-auth"
	const tokenDir = "/var/run/agentz/browser"
	const tokenPath = tokenDir + "/" + browserAgentTokenKey
	secretName := agt.Name + agentzv1alpha1.BrowserSecretSuffix
	pod.Volumes = append(pod.Volumes,
		corev1.Volume{
			Name: authVolume,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName:  secretName,
				DefaultMode: new(int32(0o440)),
				Items: []corev1.KeyToPath{
					{Key: browserAgentTokenKey, Path: browserAgentTokenKey},
					{
						Key:  agentzv1alpha1.BrowserGatewayTokenKey,
						Path: agentzv1alpha1.BrowserGatewayTokenKey,
					},
					{
						Key:  agentzv1alpha1.BrowserLoginTokenKey,
						Path: agentzv1alpha1.BrowserLoginTokenKey,
					},
				},
			}},
		},
		// The agent executes user commands. Only the worker can read the
		// credentials that authorize human viewers and website logins.
		corev1.Volume{
			Name: agentAuthVolume,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName:  secretName,
				DefaultMode: new(int32(0o440)),
				Items: []corev1.KeyToPath{{
					Key:  browserAgentTokenKey,
					Path: browserAgentTokenKey,
				}},
			}},
		},
		corev1.Volume{
			Name: "browser-tmp",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
				SizeLimit: new(resource.MustParse("1Gi")),
			}},
		},
		corev1.Volume{
			Name: "browser-shm",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
				Medium:    corev1.StorageMediumMemory,
				SizeLimit: new(resource.MustParse("256Mi")),
			}},
		},
	)
	pod.InitContainers = append(pod.InitContainers, corev1.Container{
		Name:            "browser-profile",
		Image:           r.Config.BrowserImage,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"node", "-e", "require('node:fs').mkdirSync('/pvc/browser', {recursive:true,mode:448})"},
		SecurityContext: ctrlutil.RestrictedContainer(new(true), new(agentRuntimeUID), nil),
		VolumeMounts:    []corev1.VolumeMount{{Name: agentClaimVolume, MountPath: claimRootMount}},
	})
	agent := &pod.Containers[0]
	agent.Env = append(agent.Env, corev1.EnvVar{
		Name:  "AGENTZ_BROWSER_TOKEN_PATH",
		Value: tokenPath,
	})
	agent.VolumeMounts = append(agent.VolumeMounts, corev1.VolumeMount{
		Name:      agentAuthVolume,
		MountPath: tokenDir,
		ReadOnly:  true,
	})
	health := corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{
		"curl", "-q", "--noproxy", "*", "-fsS", "http://127.0.0.1:4098/health",
	}}}
	seccomp := &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}
	if r.Config.BrowserSeccompProfile != "" {
		seccomp = &corev1.SeccompProfile{
			Type:             corev1.SeccompProfileTypeLocalhost,
			LocalhostProfile: &r.Config.BrowserSeccompProfile,
		}
	}
	security := agentSecurityContext(new(true))
	security.SeccompProfile = seccomp
	pod.Containers = append(pod.Containers, corev1.Container{
		Name:            "browser",
		Image:           r.Config.BrowserImage,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Env: []corev1.EnvVar{
			{Name: "BROWSER_TOKEN_PATH", Value: tokenPath},
			{
				Name:  "BROWSER_GATEWAY_TOKEN_PATH",
				Value: tokenDir + "/" + agentzv1alpha1.BrowserGatewayTokenKey,
			},
			{Name: "BROWSER_DATA", Value: "/var/lib/browser"},
			{
				Name:  "BROWSER_HOST",
				Value: agt.Name + "." + agt.Namespace + ".svc.cluster.local",
			},
			{
				Name:  "LOGINS_URL",
				Value: fmt.Sprintf("https://%s:%d", sinjectorHost(agt), sinjector.LoginPort),
			},
			{Name: "LOGINS_CA_PATH", Value: sinjectorCAMountPath + "/ca.crt"},
			{
				Name:  "LOGINS_TOKEN_PATH",
				Value: tokenDir + "/" + agentzv1alpha1.BrowserLoginTokenKey,
			},
		},
		Ports:           []corev1.ContainerPort{{Name: "browser", ContainerPort: agentzv1alpha1.BrowserPort}},
		SecurityContext: security,
		VolumeMounts: []corev1.VolumeMount{
			{Name: authVolume, MountPath: tokenDir, ReadOnly: true},
			caMount,
			{Name: agentClaimVolume, MountPath: "/var/lib/browser", SubPath: "browser"},
			{Name: "browser-tmp", MountPath: "/tmp"},
			{Name: "browser-shm", MountPath: "/dev/shm"},
		},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler:   health,
			PeriodSeconds:  10,
			TimeoutSeconds: 3,
		},
		StartupProbe: &corev1.Probe{
			ProbeHandler:     health,
			PeriodSeconds:    5,
			TimeoutSeconds:   3,
			FailureThreshold: 30,
		},
	})
}
