{{/*
Install namespace.
*/}}
{{- define "content-operator.namespace" -}}
{{- .Values.namespace.name -}}
{{- end -}}

{{/*
Chart label value (name-version, sanitised per Helm convention).
*/}}
{{- define "content-operator.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Common labels applied to every object. Merges in .Values.commonLabels.
*/}}
{{- define "content-operator.labels" -}}
helm.sh/chart: {{ include "content-operator.chart" . }}
app.kubernetes.io/part-of: contentremixer
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- with .Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{/*
Operator component labels (adds the name label on top of the common set).
*/}}
{{- define "content-operator.operatorLabels" -}}
app.kubernetes.io/name: {{ .Values.operator.name }}
{{ include "content-operator.labels" . }}
{{- end -}}

{{/*
Operator selector labels — the stable subset used by Deployment/Service
selectors. MUST stay a subset of the pod template labels.
*/}}
{{- define "content-operator.operatorSelectorLabels" -}}
app.kubernetes.io/name: {{ .Values.operator.name }}
{{- end -}}

{{/*
Fully-qualified operator image (tag falls back to .Chart.AppVersion).
*/}}
{{- define "content-operator.operatorImage" -}}
{{- $tag := .Values.operator.image.tag | default .Chart.AppVersion -}}
{{- printf "%s:%s" .Values.operator.image.repository $tag -}}
{{- end -}}

{{/*
ServiceAccount name.
*/}}
{{- define "content-operator.serviceAccountName" -}}
{{- .Values.serviceAccount.name | default .Values.operator.name -}}
{{- end -}}

{{/*
LiteLLM image.
*/}}
{{- define "content-operator.litellmImage" -}}
{{- printf "%s:%s" .Values.litellm.image.repository .Values.litellm.image.tag -}}
{{- end -}}

{{/*
Booth image.
*/}}
{{- define "content-operator.boothImage" -}}
{{- printf "%s:%s" .Values.booth.image.repository .Values.booth.image.tag -}}
{{- end -}}

{{/*
Booth ServiceAccount name.
*/}}
{{- define "content-operator.boothServiceAccountName" -}}
{{- .Values.booth.serviceAccount.name | default .Values.booth.name -}}
{{- end -}}

{{/*
Booth LiteLLM gateway URL. Defaults to the in-cluster litellm Service when
booth.litellmUrl is empty (same endpoint the operator writer uses).
*/}}
{{- define "content-operator.boothLitellmUrl" -}}
{{- .Values.booth.litellmUrl | default (printf "http://%s.%s.svc:%v" .Values.litellm.name (include "content-operator.namespace" .) .Values.litellm.port) -}}
{{- end -}}
