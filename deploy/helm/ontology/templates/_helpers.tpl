{{/* Chart name. */}}
{{- define "ontology.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Fully qualified release name; component resources append "-<component>". */}}
{{- define "ontology.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 40 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 40 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 40 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "ontology.selectorLabels" -}}
app.kubernetes.io/name: {{ include "ontology.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "ontology.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{ include "ontology.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "ontology.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "ontology.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/* The image of the services. */}}
{{- define "ontology.image" -}}
{{- include "ontology.imageOf" (list . .Values.image) }}
{{- end }}

{{/* An image: (list $ .Values.x.image). imageRegistry replaces the registry, which is the part of the repository before
     the first slash if that looks like a host; the path stays. */}}
{{- define "ontology.imageOf" -}}
{{- $root := index . 0 }}
{{- $image := index . 1 }}
{{- $repository := $image.repository }}
{{- with $root.Values.imageRegistry }}
{{- $parts := splitn "/" 2 $repository }}
{{- if and $parts._1 (regexMatch "[.:]|^localhost$" $parts._0) }}
{{- $repository = $parts._1 }}
{{- end }}
{{- $repository = printf "%s/%s" (trimSuffix "/" .) $repository }}
{{- end }}
{{- printf "%s:%s" $repository (default $root.Chart.AppVersion $image.tag) }}
{{- end }}

{{/* The browser URL of a host of the ingress: (list $ .Values.ingress.hosts.x). Empty if the ingress does not serve it. */}}
{{- define "ontology.ingressUrl" -}}
{{- $root := index . 0 }}
{{- $host := index . 1 }}
{{- if and $root.Values.ingress.enabled $host }}
{{- printf "%s://%s/" (ternary "https" "http" (not (empty $root.Values.ingress.tls))) $host }}
{{- end }}
{{- end }}

{{/*
Browser URL of the console: security.consoleUrl, or its Ingress host; empty without either.
*/}}
{{- define "ontology.consoleUrl" -}}
{{- default (include "ontology.ingressUrl" (list . .Values.ingress.hosts.console)) .Values.security.consoleUrl }}
{{- end }}
