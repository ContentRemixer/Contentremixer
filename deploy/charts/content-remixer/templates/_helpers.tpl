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

{{/*
Component labels — common set plus the per-component name label. `component`
is optional (adds app.kubernetes.io/component). Call with a dict:
  (dict "ctx" . "name" "booth")  or  (dict "ctx" . "name" "pgvector" "component" "vector-store")
*/}}
{{- define "content-remixer.componentLabels" -}}
app.kubernetes.io/name: {{ .name }}
{{- with .component }}
app.kubernetes.io/component: {{ . }}
{{- end }}
{{ include "content-remixer.labels" .ctx }}
{{- end -}}

{{/*
Fully-qualified Booth image. Repository falls back to "<imageRegistry>/booth".
*/}}
{{- define "content-remixer.boothImage" -}}
{{- $repo := .Values.booth.image.repository | default (printf "%s/booth" .Values.imageRegistry) -}}
{{- printf "%s:%s" $repo .Values.booth.image.tag -}}
{{- end -}}

{{/*
Fully-qualified pgvector image. Repository falls back to
"<imageRegistry>/pgvector"; appends @<digest> when postgres.image.digest is set.
*/}}
{{- define "content-remixer.pgvectorImage" -}}
{{- $repo := .Values.postgres.image.repository | default (printf "%s/pgvector" .Values.imageRegistry) -}}
{{- $ref := printf "%s:%s" $repo .Values.postgres.image.tag -}}
{{- with .Values.postgres.image.digest }}{{- $ref = printf "%s@%s" $ref . -}}{{- end -}}
{{- $ref -}}
{{- end -}}

{{/*
Fully-qualified LiteLLM image (upstream BerriAI — repository pinned in full).
*/}}
{{- define "content-remixer.litellmImage" -}}
{{- printf "%s:%s" .Values.litellm.image.repository .Values.litellm.image.tag -}}
{{- end -}}

{{/*
OTel Collector image — repository pinned in full (upstream OTel), @<digest>
appended when set.
*/}}
{{- define "content-remixer.collectorImage" -}}
{{- $img := .Values.observability.collector.image -}}
{{- $ref := printf "%s:%s" $img.repository $img.tag -}}
{{- with $img.digest }}{{- $ref = printf "%s@%s" $ref . -}}{{- end -}}
{{- $ref -}}
{{- end -}}

{{/*
postgres-exporter image — repository pinned in full (quay.io), @<digest>
appended when set.
*/}}
{{- define "content-remixer.postgresExporterImage" -}}
{{- $img := .Values.observability.postgresExporter.image -}}
{{- $ref := printf "%s:%s" $img.repository $img.tag -}}
{{- with $img.digest }}{{- $ref = printf "%s@%s" $ref . -}}{{- end -}}
{{- $ref -}}
{{- end -}}

{{/*
Issuer name for the exposure serving cert — exposure.tls.certManager.issuerName
when set, else the operator's self-signed Issuer (.Values.certManager.issuerName).
*/}}
{{- define "content-remixer.exposureIssuerName" -}}
{{- .Values.exposure.tls.certManager.issuerName | default .Values.certManager.issuerName -}}
{{- end -}}
