package steps

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// ArtifactRoute is the gateway route the AgentZ Argo artifact plugin asks
// for a presigned URL before each transfer.
const ArtifactRoute = "/internal/step-artifacts"

// ArtifactRequest names the file a step pod's artifact plugin is about to
// load or save. Size is the exact length of a save.
type ArtifactRequest struct {
	Key  string `json:"key"`
	Save bool   `json:"save"`
	Size int64  `json:"size"`
}

const (
	// TokenPath is where a step pod's artifact plugin containers, and no
	// other container, find their gateway token.
	TokenPath = "/var/run/secrets/agentz/gateway/token"
	// MaxArtifactSize caps one stored file at the largest single upload S3
	// accepts.
	MaxArtifactSize = 5 << 30

	// RunsDir holds every run's files.
	RunsDir    = "runs/"
	uploadsDir = "uploads/"
	// SkillsDir holds, in a run's files, the immutable skill versions its
	// sub-agents load, each archived under the key of its stored version.
	SkillsDir = "skills/"
	// logFile is the name Argo gives a step's archived main container log.
	logFile        = "main.log"
	resultParam    = "result"
	tokensParam    = "tokens"
	templatePrefix = "step-"
)

// tooLarge ends the gateway's refusal to store an oversized file. A failed
// step finds it in its wait container's message to name the output.
const tooLarge = " is over the 5 GiB limit of a step file"

// TooLarge explains why the gateway refuses to store size bytes at key.
func TooLarge(key string, size int64) string {
	return fmt.Sprintf("%s%s: %d bytes", key, tooLarge, size)
}

// RunPrefix is the bucket prefix holding every file of one WorkflowRun.
// Run UIDs never repeat, so a run recreated under an old name never sees
// the old run's files.
func RunPrefix(tenant, workspace string, run types.UID) string {
	return RunsDir + tenant + "/" + workspace + "/" + string(run) + "/"
}

// RunTenant names the Tenant whose Workspace namespace holds run.
func RunTenant(ctx context.Context, reader ctrlclient.Reader, run *agentzv1alpha1.StepRun) (string, error) {
	ns := &corev1.Namespace{}
	if err := reader.Get(ctx, ctrlclient.ObjectKey{Name: run.Namespace}, ns); err != nil {
		return "", err
	}
	tenant := ns.Labels[agentzv1alpha1.TenantOrganizationIDLabel]
	if tenant == "" {
		return "", fmt.Errorf("namespace %s belongs to no Tenant", ns.Name)
	}
	return tenant, nil
}

// ChatRunName names the StepRun of one generation of a conversation with one
// incarnation of an Agent.
func ChatRunName(agent types.UID, session string, generation int64) string {
	digest := sha256.Sum256(fmt.Appendf(nil, "%s/%s/%d", agent, session, generation))
	return fmt.Sprintf("chat-%x", digest[:20])
}

// File is one stored object of a run. Its key is relative to RunPrefix.
type File struct {
	Key  string
	Type gatewayapi.StepOutputType
}

var errRef = errors.New("name either an upload, or a step_id or a step of this batch with an output or log")

var transcript = gatewayapi.StepOutput{
	Name: agentzv1alpha1.StepTranscriptOutput,
	Type: gatewayapi.StepOutputTypeFile,
}

func (step Step) files() []gatewayapi.StepOutput {
	files := slices.Clone(step.Outputs)
	if step.Kind == agentzv1alpha1.StepKindSubagent {
		files = append(files, transcript)
	}
	return append(files, gatewayapi.StepOutput{Name: resultParam, Type: gatewayapi.StepOutputTypeFile})
}

// Locate resolves a reference to a file of the run that submitted batches.
// Keys come from the compiled batches, never from the reference itself.
func Locate(ref gatewayapi.ArtifactRef, batches []wfv1.Workflow) (File, error) {
	log := ref.Log != nil && *ref.Log
	if ref.Step != nil {
		return File{}, errRef
	}
	if ref.Upload != nil {
		if ref.StepId != nil || ref.Output != nil || log {
			return File{}, errRef
		}
		return File{Key: uploadsDir + *ref.Upload, Type: gatewayapi.StepOutputTypeFile}, nil
	}
	if ref.StepId == nil || (ref.Output != nil) == log {
		return File{}, errRef
	}
	id := *ref.StepId
	tmpl := stepTemplate(batches, id)
	if tmpl == nil {
		return File{}, fmt.Errorf("this run has no step %q", id)
	}
	if log {
		return File{Key: logKey(tmpl), Type: gatewayapi.StepOutputTypeFile}, nil
	}
	for _, art := range tmpl.Outputs.Artifacts {
		if fileName(art) == *ref.Output {
			return File{Key: art.Plugin.Key, Type: fileType(art)}, nil
		}
	}
	return File{}, fmt.Errorf("step %s declares no output %q", id, *ref.Output)
}

// Permits reports whether the artifact plugin of the pod running task may
// load (save false) or save key. A step reads only its declared inputs and
// writes only its declared outputs and its log.
func Permits(wf *wfv1.Workflow, task string, save bool, key string) bool {
	tmpl := wf.GetTemplateByName(templatePrefix + task)
	if tmpl == nil {
		return false
	}
	keyed := func(art wfv1.Artifact) bool { return art.Plugin.Key == key }
	if !save {
		return slices.ContainsFunc(tmpl.Inputs.Artifacts, keyed)
	}
	return key == logKey(tmpl) || slices.ContainsFunc(tmpl.Outputs.Artifacts, keyed)
}

// stepTemplate finds the template a run's batch compiled for a step id.
func stepTemplate(batches []wfv1.Workflow, id string) *wfv1.Template {
	name, task, _ := strings.Cut(id, ".")
	for i := range batches {
		if batches[i].Name == name {
			return batches[i].GetTemplateByName(templatePrefix + task)
		}
	}
	return nil
}

func succeeded(batches []wfv1.Workflow, id string) bool {
	for i := range batches {
		if node := batches[i].Status.Nodes.FindByName(id); node != nil {
			return node.Phase == wfv1.NodeSucceeded
		}
	}
	return false
}

func logKey(tmpl *wfv1.Template) string {
	return tmpl.ArchiveLocation.Plugin.Key + "/" + logFile
}

func outputKey(prefix, name string) string {
	return prefix + "/outputs/" + name
}

// fileName is the name a step gave an input or output. Argo names artifacts
// more strictly, so the artifact's own name is only an alias.
func fileName(art wfv1.Artifact) string {
	return path.Base(art.Path)
}

func fileType(art wfv1.Artifact) gatewayapi.StepOutputType {
	if art.Plugin.Configuration == string(gatewayapi.StepOutputTypeDirectory) {
		return gatewayapi.StepOutputTypeDirectory
	}
	return gatewayapi.StepOutputTypeFile
}

// addFiles turns the Agent's script template into one step's template. Its
// inputs, outputs and log go through the AgentZ artifact plugin, and only the
// plugin gets a gateway token.
func addFiles(tmpl *wfv1.Template, step Step, prefix, audience string) {
	for i, input := range step.Inputs {
		in := artifact(fmt.Sprintf("input-%d", i), path.Join(agentzv1alpha1.StepInputsDir, input.Name), input.File)
		if input.File.Type == gatewayapi.StepOutputTypeDirectory {
			in.Archive = &wfv1.ArchiveStrategy{Tar: &wfv1.TarStrategy{}}
			// Argo makes a plugin input mode 0666 unless told otherwise,
			// which a non-root step cannot enter as a directory.
			in.Mode = new(int32(0o755))
		}
		tmpl.Inputs.Artifacts = append(tmpl.Inputs.Artifacts, in)
	}
	parameter := func(name, path string) wfv1.Parameter {
		return wfv1.Parameter{
			Name:      name,
			ValueFrom: &wfv1.ValueFrom{Path: path, Default: wfv1.AnyStringPtr("")},
		}
	}
	tmpl.Outputs.Parameters = []wfv1.Parameter{parameter(resultParam, agentzv1alpha1.StepPreviewFile)}
	if step.Kind == agentzv1alpha1.StepKindSubagent {
		tmpl.Outputs.Parameters = append(tmpl.Outputs.Parameters, parameter(tokensParam, agentzv1alpha1.StepTokensFile))
	}
	for i, output := range step.files() {
		file := File{Key: outputKey(prefix, output.Name), Type: output.Type}
		alias := fmt.Sprintf("output-%d", i)
		if output.Name == resultParam {
			alias = resultParam
		}
		out := artifact(alias, path.Join(agentzv1alpha1.StepOutputsDir, output.Name), file)
		tmpl.Outputs.Artifacts = append(tmpl.Outputs.Artifacts, out)
	}
	tmpl.ArchiveLocation = &wfv1.ArtifactLocation{
		ArchiveLogs: new(true),
		Plugin:      plugin(File{Key: prefix, Type: gatewayapi.StepOutputTypeFile}),
	}
	tmpl.PodSpecPatch = tokenPatch(audience, len(tmpl.Inputs.Artifacts) > 0)
}

// artifact moves file between mount and storage through the AgentZ plugin.
// Argo itself never reads a step's outputs, because its wait container holds
// a token. The plugin archives a directory output, and Argo only unpacks a
// directory input.
func artifact(alias, mount string, file File) wfv1.Artifact {
	return wfv1.Artifact{
		Name:             alias,
		Path:             mount,
		Archive:          &wfv1.ArchiveStrategy{None: &wfv1.NoneStrategy{}},
		ArtifactLocation: wfv1.ArtifactLocation{Plugin: plugin(file)},
	}
}

// plugin locates file through the AgentZ plugin, configured with its type.
func plugin(file File) *wfv1.PluginArtifact {
	return &wfv1.PluginArtifact{
		Name:          agentzv1alpha1.StepArtifactPlugin,
		Configuration: string(file.Type),
		Key:           file.Key,
	}
}

// tokenPatch mounts a short-lived gateway token into the containers Argo
// runs the plugin in. A step without inputs has no input plugin container,
// and patching one in would add a container without an image.
func tokenPatch(audience string, inputs bool) string {
	const volume = "agentz-gateway-token"
	mounts := []corev1.VolumeMount{{Name: volume, MountPath: path.Dir(TokenPath), ReadOnly: true}}
	token := &corev1.ServiceAccountTokenProjection{
		Audience:          audience,
		ExpirationSeconds: new(int64(600)),
		Path:              path.Base(TokenPath),
	}
	source := corev1.VolumeSource{
		Projected: &corev1.ProjectedVolumeSource{
			Sources: []corev1.VolumeProjection{{ServiceAccountToken: token}},
		},
	}
	patch := corev1.PodSpec{
		Volumes: []corev1.Volume{{Name: volume, VolumeSource: source}},
		Containers: []corev1.Container{{
			Name:         "artifact-plugin-" + agentzv1alpha1.StepArtifactPlugin,
			VolumeMounts: mounts,
		}},
	}
	if inputs {
		patch.InitContainers = []corev1.Container{{
			Name:         "init-artifact-" + agentzv1alpha1.StepArtifactPlugin,
			VolumeMounts: mounts,
		}}
	}
	raw, _ := json.Marshal(patch)
	return string(raw)
}
