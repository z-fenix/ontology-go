{{/* (list $ "component") */}}
{{- define "dependencies.labels" -}}
{{- $root := index . 0 -}}
helm.sh/chart: {{ printf "%s-%s" $root.Chart.Name $root.Chart.Version | replace "+" "_" }}
app.kubernetes.io/managed-by: {{ $root.Release.Service }}
{{ include "dependencies.selectorLabels" . }}
{{- end }}

{{- define "dependencies.selectorLabels" -}}
{{- $root := index . 0 -}}
app.kubernetes.io/name: {{ $root.Chart.Name }}
app.kubernetes.io/instance: {{ $root.Release.Name }}
app.kubernetes.io/component: {{ index . 1 }}
{{- end }}

{{/* The same as ontology.imageOf in the ontology chart. */}}
{{- define "dependencies.imageOf" -}}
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

{{- define "dependencies.secret" -}}
{{- required "existingSecret is required" .Values.existingSecret }}
{{- end }}

{{/* The environment variable of a key of the Secret: (list $ "NAME" "KEY") */}}
{{- define "dependencies.secretEnv" -}}
- name: {{ index . 1 }}
  valueFrom:
    secretKeyRef:
      name: {{ include "dependencies.secret" (index . 0) }}
      key: {{ index . 2 }}
{{- end }}
