{{/* Release-scoped name prefix. */}}
{{- define "cloudrunner.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 40 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 40 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{/* Name of one component: <fullname>-<component>. */}}
{{- define "cloudrunner.name" -}}
{{- printf "%s-%s" (include "cloudrunner.fullname" .root) .component | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "cloudrunner.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .root.Chart.Name .root.Chart.Version | replace "+" "_" }}
app.kubernetes.io/part-of: cloudrunner
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
app.kubernetes.io/version: {{ .root.Chart.AppVersion | quote }}
{{ include "cloudrunner.selectorLabels" . }}
{{- end -}}

{{- define "cloudrunner.selectorLabels" -}}
app.kubernetes.io/name: {{ .component }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
{{- end -}}

{{/* Platform image: <registry>/<name>:<tag>. */}}
{{- define "cloudrunner.image" -}}
{{- $tag := .root.Values.global.imageTag | default .root.Chart.AppVersion -}}
{{- printf "%s/%s:%s" (trimSuffix "/" .root.Values.global.imageRegistry) .image $tag -}}
{{- end -}}

{{- define "cloudrunner.secretName" -}}
{{- .Values.secrets.existingSecret | default (printf "%s-secrets" (include "cloudrunner.fullname" .)) -}}
{{- end -}}

{{- define "cloudrunner.dbHost" -}}
{{- if .Values.database.bundled.enabled -}}
{{- include "cloudrunner.name" (dict "root" . "component" "postgres") -}}
{{- else -}}
{{- required "database.host is required when database.bundled.enabled is false" .Values.database.host -}}
{{- end -}}
{{- end -}}

{{- define "cloudrunner.dbPasswordSecret" -}}
{{- .Values.database.passwordSecret | default (include "cloudrunner.secretName" .) -}}
{{- end -}}

{{- define "cloudrunner.redisHost" -}}
{{- if .Values.redis.bundled.enabled -}}
{{- include "cloudrunner.name" (dict "root" . "component" "redis") -}}
{{- else -}}
{{- .Values.redis.host -}}
{{- end -}}
{{- end -}}

{{- define "cloudrunner.authUrl" -}}
{{- printf "http://%s:%d" (include "cloudrunner.name" (dict "root" . "component" "auth-service")) (int .Values.authService.port) -}}
{{- end -}}

{{- define "cloudrunner.apiUrl" -}}
{{- printf "http://%s:%d" (include "cloudrunner.name" (dict "root" . "component" "kubeopera-api")) (int .Values.kubeoperaApi.port) -}}
{{- end -}}

{{/* Environment variable from the platform secret. */}}
{{- define "cloudrunner.secretEnv" -}}
- name: {{ .name }}
  valueFrom:
    secretKeyRef:
      name: {{ include "cloudrunner.secretName" .root }}
      key: {{ .key | default .name }}
{{- end -}}

{{/* Pod-level settings shared by every workload. */}}
{{- define "cloudrunner.podCommon" -}}
{{- with .Values.global.imagePullSecrets }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.affinity }}
affinity:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

{{/* Waits for the database before a migration runs. */}}
{{- define "cloudrunner.waitForDb" -}}
- name: wait-for-db
  image: {{ .Values.database.bundled.image }}
  imagePullPolicy: {{ .Values.global.thirdPartyImagePullPolicy }}
  command: ["sh", "-c", "until pg_isready -h \"$DB_HOST\" -p \"$DB_PORT\" -U \"$DB_USER\"; do sleep 2; done"]
  env:
    - {name: DB_HOST, value: {{ include "cloudrunner.dbHost" . | quote }}}
    - {name: DB_PORT, value: {{ .Values.database.port | quote }}}
    - {name: DB_USER, value: {{ .Values.database.user | quote }}}
  securityContext:
    {{- toYaml .Values.containerSecurityContext | nindent 4 }}
    runAsUser: 70
{{- end -}}
