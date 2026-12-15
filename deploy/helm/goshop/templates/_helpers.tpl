{{- define "goshop.labels" -}}
app.kubernetes.io/part-of: goshop
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "goshop.secretEnv" -}}
{{- range $name, $key := .keys }}
- name: {{ $name }}
  valueFrom: { secretKeyRef: { name: {{ $.secret }}, key: {{ $key }}, optional: {{ $.optional | default false }} } }
{{- end }}
{{- end }}

{{- define "goshop.containerSecurity" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities: { drop: [ALL] }
{{- end }}
