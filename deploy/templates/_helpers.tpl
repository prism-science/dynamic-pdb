{{- define "dynamic-pdb.fullname" -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.backendName" -}}
{{- printf "%s-backend" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.websiteName" -}}
{{- printf "%s-website" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.s3proxyName" -}}
{{- printf "%s-s3proxy" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.migrationsName" -}}
{{- printf "%s-migrations" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.mmseqsJobName" -}}
{{- printf "%s-mmseqs-job" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.checksumJobName" -}}
{{- printf "%s-checksum-job" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.archiveRederiveJobName" -}}
{{- printf "%s-archive-rederive-job" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.archiveAnnotationsJobName" -}}
{{- printf "%s-archive-annotations-job" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.altlocRecomputeJobName" -}}
{{- printf "%s-altloc-recompute-job" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- /* Takes a dict: root (the chart context) and mode (weekly or backfill). */ -}}
{{- define "dynamic-pdb.archiveImportJobName" -}}
{{- printf "%s-archive-import-%s" (include "dynamic-pdb.fullname" .root) .mode | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.modelCompoundsJobName" -}}
{{- printf "%s-model-compounds-job" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.modelRsccJobName" -}}
{{- printf "%s-model-rscc-job" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.coordinateIndexJobName" -}}
{{- printf "%s-coordinate-index-job" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.archiveWorkerName" -}}
{{- printf "%s-archive-worker" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.mmseqsCacheName" -}}
{{- printf "%s-mmseqs-cache" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.stripApiPrefixName" -}}
{{- printf "%s-strip-api-prefix" (include "dynamic-pdb.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dynamic-pdb.dbSecretName" -}}
{{- default (include "dynamic-pdb.fullname" .) .Values.backend.dbSecretName -}}
{{- end -}}

{{- define "dynamic-pdb.appSecretName" -}}
{{- default (include "dynamic-pdb.backendName" .) .Values.backend.appSecretName -}}
{{- end -}}

{{- define "dynamic-pdb.s3SecretName" -}}
{{- default (printf "%s-s3-data" (include "dynamic-pdb.fullname" .)) .Values.backend.s3SecretName -}}
{{- end -}}

{{- define "dynamic-pdb.s3proxySecretName" -}}
{{- default (printf "%s-s3proxy-aws" (include "dynamic-pdb.fullname" .)) .Values.s3proxy.awsSecretName -}}
{{- end -}}

{{- define "dynamic-pdb.labels" -}}
app.kubernetes.io/part-of: dynamic-pdb
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "dynamic-pdb.backend.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.backendName" . }}
app.kubernetes.io/component: backend
{{- end -}}

{{- define "dynamic-pdb.website.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.websiteName" . }}
app.kubernetes.io/component: website
{{- end -}}

{{- define "dynamic-pdb.s3proxy.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.s3proxyName" . }}
app.kubernetes.io/component: s3proxy
{{- end -}}

{{- define "dynamic-pdb.mmseqsJob.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.mmseqsJobName" . }}
app.kubernetes.io/component: mmseqs-job
{{- end -}}

{{- define "dynamic-pdb.checksumJob.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.checksumJobName" . }}
app.kubernetes.io/component: checksum-job
{{- end -}}

{{- define "dynamic-pdb.archiveRederiveJob.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.archiveRederiveJobName" . }}
app.kubernetes.io/component: archive-rederive-job
{{- end -}}

{{- define "dynamic-pdb.archiveAnnotationsJob.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.archiveAnnotationsJobName" . }}
app.kubernetes.io/component: archive-annotations-job
{{- end -}}

{{- define "dynamic-pdb.altlocRecomputeJob.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.altlocRecomputeJobName" . }}
app.kubernetes.io/component: altloc-recompute-job
{{- end -}}

{{- /* Takes a dict: root (the chart context) and mode (weekly or backfill). */ -}}
{{- define "dynamic-pdb.archiveImportJob.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.archiveImportJobName" . }}
app.kubernetes.io/component: archive-import-{{ .mode }}
{{- end -}}

{{- define "dynamic-pdb.modelCompoundsJob.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.modelCompoundsJobName" . }}
app.kubernetes.io/component: model-compounds-job
{{- end -}}

{{- define "dynamic-pdb.modelRsccJob.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.modelRsccJobName" . }}
app.kubernetes.io/component: model-rscc-job
{{- end -}}

{{- define "dynamic-pdb.coordinateIndexJob.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.coordinateIndexJobName" . }}
app.kubernetes.io/component: coordinate-index-job
{{- end -}}

{{- define "dynamic-pdb.archiveWorker.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dynamic-pdb.archiveWorkerName" . }}
app.kubernetes.io/component: archive-worker
{{- end -}}
