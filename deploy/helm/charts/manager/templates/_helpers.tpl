{{- define "manager.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "manager.browserImage" -}}
{{- $image := .Values.browser.image -}}
{{- if $image.reference -}}
{{- $image.reference -}}
{{- else if $image.digest -}}
{{- printf "%s@%s" $image.repository $image.digest -}}
{{- else -}}
{{- $tag := default (printf "v%s" .Chart.AppVersion) $image.tag -}}
{{- printf "%s:%s" $image.repository $tag -}}
{{- end -}}
{{- end -}}

{{- define "manager.builderImage" -}}
{{- $image := .Values.environments.builder.image -}}
{{- if $image.digest -}}
{{- printf "%s@%s" $image.repository $image.digest -}}
{{- else -}}
{{- printf "%s:%s" $image.repository (default (printf "v%s" .Chart.AppVersion) $image.tag) -}}
{{- end -}}
{{- end -}}

{{- define "manager.builderServiceAccountName" -}}
{{- default (printf "%s-builder" (include "manager.fullname" .) | trunc 63 | trimSuffix "-") .Values.environments.builder.serviceAccount.name -}}
{{- end -}}

{{- define "manager.browserSeccompProfile" -}}
{{- if .Values.browser.seccomp.localhostProfile -}}
{{- .Values.browser.seccomp.localhostProfile -}}
{{- else if .Values.browser.seccomp.enabled -}}
{{- $amd64 := .Files.Get "files/browser-seccomp-amd64.json" -}}
{{- $arm64 := .Files.Get "files/browser-seccomp-arm64.json" -}}
{{- printf "agentz/browser-%s.json" (printf "%s%s" $amd64 $arm64 | sha256sum) -}}
{{- end -}}
{{- end -}}

{{- define "manager.fullname" -}}
{{- default (printf "%s%s" (include "manager.namespacedPrefix" .Release) (include "manager.name" .)) .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "manager.clusterFullname" -}}
{{- default (printf "%s-%s" .Release.Name (include "manager.name" .)) .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "manager.namespacedPrefix" -}}
{{- if not (and (eq .Name "agentz") (hasPrefix "agentz-" .Namespace)) -}}
{{- printf "%s-" .Name -}}
{{- end -}}
{{- end -}}

{{- define "manager.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" -}}
{{- end -}}

{{- define "manager.labels" -}}
helm.sh/chart: {{ include "manager.chart" . }}
app.kubernetes.io/name: {{ include "manager.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/part-of: agentz
app.kubernetes.io/component: manager
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "manager.selectorLabels" -}}
app.kubernetes.io/name: {{ include "manager.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
control-plane: controller-manager
{{- end -}}

{{- define "manager.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (printf "%s" (include "manager.fullname" .)) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{- define "manager.gatewayServiceAccountName" -}}
{{- if .Values.config.worker -}}
{{- include "worker.runtimeName" . -}}
{{- else -}}
{{- $namespace := default .Release.Namespace .Values.config.gatewayServiceAccountNamespace -}}
{{- $prefix := include "manager.namespacedPrefix" (dict "Name" .Release.Name "Namespace" $namespace) -}}
{{- default (printf "%sgateway" $prefix | trunc 63 | trimSuffix "-") .Values.config.gatewayServiceAccountName -}}
{{- end -}}
{{- end -}}

{{- define "manager.webhookSecretName" -}}
{{- default (printf "%s-webhook-server-cert" (include "manager.fullname" .)) .Values.certManager.webhookSecretName -}}
{{- end -}}

{{- define "manager.webhookSelfSignedIssuerName" -}}
{{- printf "%s%s" (include "manager.namespacedPrefix" .Release) .Values.certManager.issuerName | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "manager.webhookCAName" -}}
{{- printf "%swebhook-ca" (include "manager.namespacedPrefix" .Release) -}}
{{- end -}}

{{- define "manager.webhookCAIssuerName" -}}
{{- printf "%swebhook-ca-issuer" (include "manager.namespacedPrefix" .Release) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "manager.webhookCertificateName" -}}
{{- printf "%s-%s" (include "manager.fullname" .) .Values.certManager.webhookCertificateName | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "manager.inferenceSecretStoreName" -}}
{{- default (printf "%s-inference" .Release.Name) .Values.inference.externalSecrets.storeName | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "manager.delegationNamespace" -}}
{{- $agentz := .Values.global.agentz | default dict -}}
{{- if not $agentz.umbrella -}}
{{- .Values.delegation.namespace -}}
{{- else if or $agentz.delegationEnabled $agentz.copilotStudioEnabled -}}
{{- default (printf "%s-gateway-delegations" .Release.Name | trunc 63 | trimSuffix "-") .Values.delegation.namespace -}}
{{- end -}}
{{- end -}}
