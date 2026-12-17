{{- define "stonksnitch.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "stonksnitch.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "stonksnitch.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{ include "stonksnitch.selectorLabels" . }}
app.kubernetes.io/version: {{ .Values.image.tag | default .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "stonksnitch.selectorLabels" -}}
app.kubernetes.io/name: {{ include "stonksnitch.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/* Fails rendering for configurations that cannot work. */}}
{{- define "stonksnitch.validate" -}}
{{- if not .Values.existingSecret }}
{{- fail "existingSecret is required: the name of a Secret holding STONKSNITCH_DATABASE__URL, the API tokens and the broker keys" }}
{{- end }}
{{- end }}

{{/* The rendered config file. */}}
{{- define "stonksnitch.config" -}}
{{- $cfg := deepCopy .Values.config }}
{{- $_ := set $cfg "listen" (printf ":%d" (int .Values.service.port)) }}
{{- toYaml $cfg }}
{{- end }}
