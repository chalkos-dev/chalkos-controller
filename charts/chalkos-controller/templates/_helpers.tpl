{{/* The labels of every object: install.yaml's, and Helm's. */}}
{{- define "chalkos-controller.labels" -}}
app.kubernetes.io/name: chalkos-controller
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end }}

{{/* The image by its tag and, when set, its digest. */}}
{{- define "chalkos-controller.image" -}}
{{- $tag := .Values.image.tag | default (printf "v%s" .Chart.AppVersion) -}}
{{- with .Values.image.digest -}}
{{ printf "%s:%s@%s" $.Values.image.repository $tag . }}
{{- else -}}
{{ printf "%s:%s" .Values.image.repository $tag }}
{{- end -}}
{{- end }}
