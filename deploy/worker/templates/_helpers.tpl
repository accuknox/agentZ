{{- define "worker.preflightName" -}}
{{- printf "%s-preflight" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "worker.preflightLabels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
app.kubernetes.io/name: preflight
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/part-of: agentz
app.kubernetes.io/component: preflight
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "worker.image" -}}
{{- $tag := default (printf "v%s" .chart.AppVersion) .image.tag -}}
{{- .image.repository }}{{ if .image.digest }}@{{ .image.digest }}{{ else }}:{{ $tag }}{{ end -}}
{{- end -}}

{{- define "worker.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/part-of: agentz
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "worker.connectorName" -}}
{{- printf "%s-connector" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- /* The manager sends telemetry to this name unless told otherwise. */ -}}
{{- define "worker.observerName" -}}
{{- printf "%sobserver" (include "manager.namespacedPrefix" .Release) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "worker.runtimeName" -}}
{{- printf "%s-runtime" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
