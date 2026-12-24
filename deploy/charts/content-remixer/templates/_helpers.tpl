{{/*
Install namespace.
*/}}
{{- define "content-remixer.namespace" -}}
{{- .Values.namespace.name -}}
{{- end -}}

{{/*
Chart label value (name-version, sanitised per Helm convention).
*/}}
{{- define "content-remixer.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Common labels applied to every object. Merges in .Values.commonLabels.
*/}}
{{- define "content-remixer.labels" -}}
helm.sh/chart: {{ include "content-remixer.chart" . }}
app.kubernetes.io/part-of: contentremixer
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- with .Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{/*
Operator component labels (adds the name label on top of the common set).
*/}}
{{- define "content-remixer.operatorLabels" -}}
app.kubernetes.io/name: {{ .Values.operator.name }}
{{ include "content-remixer.labels" . }}
{{- end -}}

{{/*
Operator selector labels — the stable subset used by Deployment/Service
selectors. MUST stay a subset of the pod template labels.
*/}}
{{- define "content-remixer.operatorSelectorLabels" -}}
app.kubernetes.io/name: {{ .Values.operator.name }}
{{- end -}}

{{/*
Fully-qualified operator image. Repository falls back to
"<imageRegistry>/content-operator"; tag falls back to .Chart.AppVersion.
*/}}
{{- define "content-remixer.operatorImage" -}}
{{- $repo := .Values.operator.image.repository | default (printf "%s/content-operator" .Values.imageRegistry) -}}
{{- $tag := .Values.operator.image.tag | default .Chart.AppVersion -}}
{{- printf "%s:%s" $repo $tag -}}
{{- end -}}

{{/*
ServiceAccount name.
*/}}
{{- define "content-remixer.serviceAccountName" -}}
{{- .Values.serviceAccount.name | default .Values.operator.name -}}
{{- end -}}
