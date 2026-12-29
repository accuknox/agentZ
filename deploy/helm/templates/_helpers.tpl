{{- define "agentz.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" -}}
{{- end -}}

{{- define "agentz.labels" -}}
helm.sh/chart: {{ include "agentz.chart" . }}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/part-of: agentz
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "agentz.namespacedPrefix" -}}
{{- if not (and (eq .Name "agentz") (hasPrefix "agentz-" .Namespace)) -}}
{{- printf "%s-" .Name -}}
{{- end -}}
{{- end -}}
