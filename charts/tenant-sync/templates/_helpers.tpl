{{/* Chart name */}}
{{- define "tenant-sync.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Fully qualified name; at most 52 characters, so CronJob names (and their Job suffix) stay valid */}}
{{- define "tenant-sync.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 52 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 52 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 52 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "tenant-sync.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{ include "tenant-sync.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "tenant-sync.selectorLabels" -}}
app.kubernetes.io/name: {{ include "tenant-sync.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "tenant-sync.image" -}}
{{- if .Values.image.digest }}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest }}
{{- else }}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) }}
{{- end }}
{{- end }}

{{/* Name of the ConfigMap with the manifest */}}
{{- define "tenant-sync.configMapName" -}}
{{- if .Values.manifest.existingConfigMap }}
{{- .Values.manifest.existingConfigMap }}
{{- else }}
{{- include "tenant-sync.fullname" . }}-manifest
{{- end }}
{{- end }}

{{/* The manifest content rendered from values */}}
{{- define "tenant-sync.manifestContent" -}}
{{- if kindIs "string" .Values.manifest.content }}
{{- .Values.manifest.content }}
{{- else }}
{{- toYaml .Values.manifest.content }}
{{- end }}
{{- end }}

{{- define "tenant-sync.validate" -}}
{{- if not .Values.credentials.existingSecret }}
{{- fail "credentials.existingSecret is required: the name of a Secret with C8Y_HOST, C8Y_USER and C8Y_PASSWORD" }}
{{- end }}
{{- if not .Values.credentials.keys.host }}
{{- fail "credentials.keys.host is required" }}
{{- end }}
{{- if and .Values.manifest.existingConfigMap .Values.manifest.content }}
{{- fail "set either manifest.content or manifest.existingConfigMap, not both" }}
{{- end }}
{{- if not (or .Values.manifest.existingConfigMap .Values.manifest.content) }}
{{- fail "set manifest.content or manifest.existingConfigMap" }}
{{- end }}
{{- end }}

{{/*
Pod template spec. Call with a dict:
  root: the chart context
  args: the extra arguments of the Job or CronJob
  dry: run a drift check (--dry --fail-on-change)
*/}}
{{- define "tenant-sync.podSpec" -}}
{{- $root := .root -}}
{{- $v := $root.Values -}}
metadata:
  labels:
    {{- include "tenant-sync.selectorLabels" $root | nindent 4 }}
    {{- with $v.podLabels }}
    {{- toYaml . | nindent 4 }}
    {{- end }}
  {{- $annotations := deepCopy $v.podAnnotations }}
  {{- if not $v.manifest.existingConfigMap }}
  {{- $_ := set $annotations "checksum/manifest" (include "tenant-sync.manifestContent" $root | sha256sum) }}
  {{- end }}
  {{- with $annotations }}
  annotations:
    {{- toYaml . | nindent 4 }}
  {{- end }}
spec:
  restartPolicy: Never
  {{- with $v.serviceAccountName }}
  serviceAccountName: {{ . }}
  {{- end }}
  automountServiceAccountToken: {{ $v.automountServiceAccountToken }}
  {{- with $v.priorityClassName }}
  priorityClassName: {{ . }}
  {{- end }}
  {{- with $v.imagePullSecrets }}
  imagePullSecrets:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $v.podSecurityContext }}
  securityContext:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  containers:
    - name: tenant-sync
      image: {{ include "tenant-sync.image" $root | quote }}
      imagePullPolicy: {{ $v.image.pullPolicy }}
      args:
        - run
        - {{ printf "/manifest/%s" $v.manifest.file | quote }}
        - --secrets-file
        - {{ printf "%s/%s" $v.data.mountPath (regexReplaceAll "\\.ya?ml$" $v.manifest.file ".secrets.yaml") | quote }}
        {{- if $v.report.enabled }}
        - --report
        - {{ printf "%s/%s" $v.data.mountPath $v.report.file | quote }}
        {{- end }}
        {{- if .dry }}
        - --dry
        - --fail-on-change
        {{- end }}
        {{- range concat $v.extraArgs .args }}
        - {{ . | quote }}
        {{- end }}
      env:
        {{- $secret := $v.credentials.existingSecret }}
        {{- range $name, $key := dict "C8Y_HOST" $v.credentials.keys.host "C8Y_TENANT" $v.credentials.keys.tenant "C8Y_USER" $v.credentials.keys.user "C8Y_PASSWORD" $v.credentials.keys.password "C8Y_TOKEN" $v.credentials.keys.token }}
        {{- if $key }}
        - name: {{ $name }}
          valueFrom:
            secretKeyRef:
              name: {{ $secret }}
              key: {{ $key }}
              optional: {{ ne $name "C8Y_HOST" }}
        {{- end }}
        {{- end }}
        {{- if $v.sops.existingSecret }}
        - name: SOPS_AGE_KEY_FILE
          value: {{ printf "/etc/sops/%s" $v.sops.key | quote }}
        {{- end }}
        {{- with $v.extraEnv }}
        {{- toYaml . | nindent 8 }}
        {{- end }}
      {{- with $v.extraEnvFrom }}
      envFrom:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      {{- with $v.securityContext }}
      securityContext:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      {{- with $v.resources }}
      resources:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      volumeMounts:
        - name: manifest
          mountPath: /manifest
          readOnly: true
        - name: tmp
          mountPath: /tmp
        - name: data
          mountPath: {{ $v.data.mountPath }}
        {{- if $v.sops.existingSecret }}
        - name: sops
          mountPath: /etc/sops
          readOnly: true
        {{- end }}
  volumes:
    - name: manifest
      configMap:
        name: {{ include "tenant-sync.configMapName" $root }}
    - name: tmp
      emptyDir:
        {{- with $v.tmp.sizeLimit }}
        sizeLimit: {{ . }}
        {{- end }}
    - name: data
      {{- if $v.data.volume }}
      {{- toYaml $v.data.volume | nindent 6 }}
      {{- else }}
      emptyDir: {}
      {{- end }}
    {{- if $v.sops.existingSecret }}
    - name: sops
      secret:
        secretName: {{ $v.sops.existingSecret }}
        defaultMode: 0400
    {{- end }}
  {{- with $v.nodeSelector }}
  nodeSelector:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $v.tolerations }}
  tolerations:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $v.affinity }}
  affinity:
    {{- toYaml . | nindent 4 }}
  {{- end }}
{{- end }}
