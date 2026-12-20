{{/*
Each of these named templates renders one service's config.yaml body, ported
1:1 from deploy/roles/deploy/templates/<service>-config.yaml.j2. They're
included from configsecret.yaml with the root context (`.`), so they can
reach both plain values (.Values.xxx) and secrets (.Values.secrets.xxx)
merged in from the decrypted SOPS file at install time.
*/}}

{{- define "memelo.config.auth-service" -}}
log:
  Level: info

server:
  ListenAddress: :{{ (index .Values.services "auth-service").port }}

postgres:
  Dsn: "postgres://{{ .Values.secrets.postgresUser }}:{{ .Values.secrets.postgresPassword }}@{{ .Values.secrets.postgresHost }}:{{ .Values.secrets.postgresPort }}/{{ .Values.postgres.authDb }}?sslmode=disable"
{{- end }}

{{- /*
Connection to the external Kafka cluster, shared by the services that take
job requests and publish results over Kafka. The chart deploys no Kafka.
*/ -}}
{{- define "memelo.kafka.connection" }}
  Brokers: {{ .Values.secrets.kafkaBrokers | quote }}
  Tls: {{ .Values.kafka.tls }}
  SaslMechanism: {{ .Values.kafka.saslMechanism | quote }}
  SaslUsername: {{ .Values.secrets.kafkaUsername | quote }}
  SaslPassword: {{ .Values.secrets.kafkaPassword | quote }}
{{- end }}

{{- define "memelo.config.ffmpeg-service" -}}
log:
  Level: info

server:
  ListenAddress: :{{ (index .Values.services "ffmpeg-service").port }}

temp-storage:
  Endpoint: {{ .Values.s3.endpoint }}
  AccessKey: {{ .Values.secrets.s3AccessKey }}
  SecretKey: {{ .Values.secrets.s3SecretKey }}
  Bucket: {{ .Values.s3.tempBucket }}
  Secure: {{ .Values.s3.secure }}

ffmpeg:
  FfmpegBinary: ffmpeg
  FfprobeBinary: ffprobe
  CpuLimit: {{ .Values.ffmpeg.cpuLimit }}
  ThreadsLimit: {{ .Values.ffmpeg.threadsLimit }}

postgres:
  Dsn: "postgres://{{ .Values.secrets.postgresUser }}:{{ .Values.secrets.postgresPassword }}@{{ .Values.secrets.postgresHost }}:{{ .Values.secrets.postgresPort }}/{{ .Values.postgres.ffmpegDb }}?sslmode=disable"

job:
  MaxConcurrentJobs: 4
  JobTtlSeconds: 3600
  StartupJobLimit: 10
  LeaseSeconds: 60
  JobTimeoutSeconds: 300
  MaxAttempts: 3
  CleanupIntervalSeconds: 60

kafka:{{ include "memelo.kafka.connection" . }}
  GroupId: {{ .Values.kafka.groups.ffmpeg }}
  RequestTopic: {{ .Values.kafka.topics.ffmpegRequest }}
  ResponseTopic: {{ .Values.kafka.topics.ffmpegResponse }}
{{- end }}

{{- define "memelo.config.storage-service" -}}
log:
  Level: info

server:
  ListenAddress: :{{ (index .Values.services "storage-service").port }}

extracting:
  embedding-dimensions: {{ .Values.extracting.embeddingDimensions | int64 }}
  video-slice-interval-sec: {{ .Values.extracting.videoSliceIntervalSec }}
  separate-audio: {{ .Values.extracting.separateAudio }}

search:
  SemanticDuplicateThreshold: 0.955
  PercentageDuplicatePartsThreshold: 0.7
  SemanticTextSearchThreshold: 0.5
  Fuzziness: "AUTO:4,8"

media-storage:
  Endpoint: {{ .Values.s3.endpoint }}
  AccessKey: {{ .Values.secrets.s3AccessKey }}
  SecretKey: {{ .Values.secrets.s3SecretKey }}
  Bucket: {{ .Values.s3.mediaBucket }}
  Secure: {{ .Values.s3.secure }}

temp-storage:
  Endpoint: {{ .Values.s3.endpoint }}
  AccessKey: {{ .Values.secrets.s3AccessKey }}
  SecretKey: {{ .Values.secrets.s3SecretKey }}
  Bucket: {{ .Values.s3.tempBucket }}
  Secure: {{ .Values.s3.secure }}

metadata-db:
  Elastic:
    Addresses:
    Username:
    Password:
    CloudID: {{ .Values.secrets.elasticCloudId }}
    ApiKey: {{ .Values.secrets.elasticApiKey }}
  Index: {{ .Values.elastic.metadataIndex }}

tag-db:
  Elastic:
    Addresses:
    Username:
    Password:
    CloudID: {{ .Values.secrets.elasticCloudId }}
    ApiKey: {{ .Values.secrets.elasticApiKey }}
  Index: {{ .Values.elastic.tagIndex }}

image-converter:
  ThumbSize: 360

ffmpeg:
  FfmpegBinary: ffmpeg
  FfprobeBinary: ffprobe
  CpuLimit: {{ .Values.ffmpeg.cpuLimit }}
  ThreadsLimit: {{ .Values.ffmpeg.threadsLimit }}

ffmpeg-service:
  # ffmpeg outputs must outlive job.DeadlineSeconds
  RetentionSeconds: 86400

postgres:
  Dsn: "postgres://{{ .Values.secrets.postgresUser }}:{{ .Values.secrets.postgresPassword }}@{{ .Values.secrets.postgresHost }}:{{ .Values.secrets.postgresPort }}/{{ .Values.postgres.storageDb }}?sslmode=disable"

job:
  MaxConcurrentJobs: 4
  LeaseSeconds: 60
  MaxAttempts: 3
  RetryBackoffSeconds: 5
  DeadlineSeconds: 7200
  RequestTimeoutSeconds: 600
  MaxRequestSends: 3
  MaxRequestAttempts: 2
  SchedulerIntervalSeconds: 5
  ClaimLimit: 20
  TtlSeconds: 604800

kafka:{{ include "memelo.kafka.connection" . }}
  GroupId: {{ .Values.kafka.groups.storage }}
  RequestTopic: {{ .Values.kafka.topics.storageRequest }}
  ResponseTopic: {{ .Values.kafka.topics.storageResponse }}
  FfmpegRequestTopic: {{ .Values.kafka.topics.ffmpegRequest }}
  FfmpegResponseTopic: {{ .Values.kafka.topics.ffmpegResponse }}

extractor-provider: {{ .Values.providers.extractor }}
embedder-provider: {{ .Values.providers.embedder }}

gemini-extractor:
  apikey: {{ .Values.secrets.geminiApiKey }}
  apiendpoint: {{ .Values.gemini.extractorApiEndpoint }}
  model-image: {{ .Values.gemini.extractorModelImage }}
  model-video: {{ .Values.gemini.extractorModelVideo }}
  model-audio: {{ .Values.gemini.extractorModelAudio }}
  image-extract-prompt: "Analyze this media and call the extract_metadata function with your findings. If you found nothing for parameter, leave parameter empty (except caption). Always preserve original language, and use correct alphabet (cyrillic, latin)"
  video-extract-prompt: "Analyze this media and call the extract_metadata function with your findings. If you found nothing for parameter, leave parameter empty (except caption). Always preserve original language, and use correct alphabet (cyrillic, latin)"
  audio-extract-prompt: "Analyze this media and call the extract_metadata function with your findings. If you found nothing for parameter, leave parameter empty (except caption). Always preserve original language, and use correct alphabet (cyrillic, latin)"
  output-tool-description: "Extract structured metadata from the media"
  output-tool-transcription-desc: "Audio transcription or speech-to-text content from the media. Preserve original language. Capture speech and music lyrics."
  output-tool-on-screen-text-desc: "Any text visible on screen (OCR). Preserve original language"
  output-tool-caption-desc: "A small caption summarizing the media content. Must not be more than 2-3 words"
  output-tool-has-music-desc: "true if music (a song or instrumental music) plays in the media, even quietly in the background; false if there is only speech, noise or silence"
  combine-prompt: "Multiple extractions of video segments are provided below. Segments may overlap one another. Merge on-screen text and transcripts. Pick the most fitting caption. Synthesize them into a single portion of data and call extract_metadata."
  duplicate-prompt: "Are these two images is same, has same idea, same meaning, same characters, etc? Pass true to tool check_duplicate if images is same, or false otherwise."

gemini-embedding:
  apikey: {{ .Values.secrets.geminiApiKey }}
  apiendpoint: {{ .Values.gemini.embeddingApiEndpoint }}
  model: {{ .Values.gemini.embeddingModel }}

openrouter-extractor:
  apikey: {{ .Values.secrets.openrouterApiKey }}
  model-image: {{ .Values.openrouter.extractorModelImage }}
  model-video: {{ .Values.openrouter.extractorModelVideo }}
  model-audio: {{ .Values.openrouter.extractorModelAudio }}
  image-extract-prompt: "You are combined media/audio to text extractor. Analyze this media and call the extract_metadata function with your findings. If you found nothing for parameter, leave parameter empty (except caption). Always preserve original language, and use correct alphabet (cyrillic, latin). Always return only text/words/lyrics that actually was in media - do not try to write full fragment, return only data that is actually inside media"
  video-extract-prompt: "You are combined media/audio to text extractor. Analyze this media and call the extract_metadata function with your findings. If you found nothing for parameter, leave parameter empty (except caption). Always preserve original language, and use correct alphabet (cyrillic, latin). Always return only text/words/lyrics that actually was in media - do not try to write full fragment, return only data that is actually inside media"
  audio-extract-prompt: "You are audio to text extractor. Analyze this audio and call the extract_metadata function with your findings. If you found nothing for parameter, leave parameter empty (except caption). Always preserve original language, and use correct alphabet (cyrillic, latin). Always return only text/words/lyrics that actually was in media - do not try to write full fragment, return only data that is actually inside media. If something is too quiet, ignore it."
  output-tool-description: "Extract structured metadata from the media"
  output-tool-transcription-desc: "Audio transcription or speech-to-text content from the media. Preserve original language. Capture speech and music lyrics."
  output-tool-on-screen-text-desc: "Any text visible on screen (OCR). Preserve original language"
  output-tool-caption-desc: "A small caption summarizing the media content. Must not be more than 2-3 words"
  output-tool-has-music-desc: "true if music (a song or instrumental music) plays in the media, even quietly in the background; false if there is only speech, noise or silence"
  combine-prompt: "Multiple extractions of video segments are provided below. Segments may overlap one another. Merge on-screen text and transcripts. Pick the most fitting caption. Synthesize them into a single portion of data and call extract_metadata."
  duplicate-prompt: "Are these two images is same, has same idea, same meaning, same characters, etc? Pass true to tool check_duplicate if images is same, or false otherwise."

openrouter-embedding:
  apikey: {{ .Values.secrets.openrouterApiKey }}
  model: {{ .Values.openrouter.embeddingModel }}

audd:
  api-token: {{ .Values.secrets.auddApiToken | default "" | quote }}
  return: {{ .Values.audd.return | quote }}
  max-slices: {{ .Values.audd.maxSlices }}

tagging:
  provider: {{ .Values.tagging.provider | quote }}
  # empty turns tagging off
  apikey: {{ .Values.secrets.taggingApiKey | default "" | quote }}
  model: {{ .Values.tagging.model | quote }}
  {{- with .Values.tagging.providers }}
  providers:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  resolution: {{ .Values.tagging.resolution | quote }}
  threshold: {{ .Values.tagging.threshold }}
  max-tags: {{ .Values.tagging.maxTags }}
  max-questions: {{ .Values.tagging.maxQuestions }}
  timeout-seconds: {{ .Values.tagging.timeoutSeconds }}
{{- end }}

{{- define "memelo.config.telegram-service" -}}
log:
  Level: info

server:
  ListenAddress: :{{ (index .Values.services "telegram-service").port }}

telegram:
  Token: {{ .Values.secrets.telegramToken }}
  Debug: false
  ServiceChatId: {{ .Values.secrets.telegramServiceChatId | default 0 | int64 }}

mtproto:
  ApiId: {{ .Values.secrets.telegramApiId | default 0 | int64 }}
  ApiHash: {{ .Values.secrets.telegramApiHash | quote }}

inline:
  PageSize: 20
  LargeMediaThresholdMb: {{ .Values.telegram.largeMediaThresholdMb | int64 }}

storage-service:
  Uri: "http://storage-service:{{ (index .Values.services "storage-service").port }}"

auth-service:
  Uri: "http://auth-service:{{ (index .Values.services "auth-service").port }}"

postgres:
  Dsn: "postgres://{{ .Values.secrets.postgresUser }}:{{ .Values.secrets.postgresPassword }}@{{ .Values.secrets.postgresHost }}:{{ .Values.secrets.postgresPort }}/{{ .Values.postgres.telegramDb }}?sslmode=disable"

user-account:
  StaticUuid: "00000000-0000-0000-0000-000000000000"

webhook:
  ExternalUrl: "https://{{ .Values.ingress.webhookDomain }}"

kafka:{{ include "memelo.kafka.connection" . }}
  GroupId: {{ .Values.kafka.groups.telegram }}
  StorageRequestTopic: {{ .Values.kafka.topics.storageRequest }}
  StorageResponseTopic: {{ .Values.kafka.topics.storageResponse }}
  YoutubeRequestTopic: {{ .Values.kafka.topics.youtubeRequest }}
  YoutubeResponseTopic: {{ .Values.kafka.topics.youtubeResponse }}

job:
  MaxAttempts: 5
  LeaseSeconds: 60
  BackoffMs: 2000
  DeadlineSeconds: 1800
  UnsentSeconds: 30
  ResendSeconds: 600
  RetentionHours: 24
  TickMs: 2000
  Workers: 16

temp-storage:
  Endpoint: {{ .Values.s3.endpoint }}
  AccessKey: {{ .Values.secrets.s3AccessKey }}
  SecretKey: {{ .Values.secrets.s3SecretKey }}
  Bucket: {{ .Values.s3.tempBucket }}
  Secure: {{ .Values.s3.secure }}

permissions:
    Create:
      AllowedUserIds:
      {{- range .Values.permissions.createAllowed }}
        - {{ . }}
      {{- end }}

    Delete:
      AllowedUserIds:
      {{- range .Values.permissions.deleteAllowed }}
        - {{ . }}
      {{- end }}

    Recompute:
      AllowedUserIds:
      {{- range .Values.permissions.recomputeAllowed }}
        - {{ . }}
      {{- end }}

    Search:
      AllowedUserIds:
      {{- range .Values.permissions.searchAllowed }}
        - {{ . }}
      {{- end }}
{{- end }}

{{- define "memelo.config.youtube-service" -}}
log:
  Level: info

server:
  ListenAddress: :{{ (index .Values.services "youtube-service").port }}

temp-storage:
  Endpoint: {{ .Values.s3.endpoint }}
  AccessKey: {{ .Values.secrets.s3AccessKey }}
  SecretKey: {{ .Values.secrets.s3SecretKey }}
  Bucket: {{ .Values.s3.tempBucket }}
  Secure: {{ .Values.s3.secure }}

postgres:
  Dsn: "postgres://{{ .Values.secrets.postgresUser }}:{{ .Values.secrets.postgresPassword }}@{{ .Values.secrets.postgresHost }}:{{ .Values.secrets.postgresPort }}/{{ .Values.postgres.youtubeDb }}?sslmode=disable"

youtube:
  MaxVideoSizeBytes: 524288000
  TempDir: "/tmp"
  JobTtlSeconds: 3600
  StartupJobLimit: 10
  LeaseSeconds: 300
  JobTimeoutSeconds: 900
  MaxAttempts: 3
  CleanupIntervalSeconds: 60
  ApiKey: {{ .Values.secrets.youtubeProviderApiKey }}
  ApiHost: p.savenow.to
  VideoFormat: "720"
  MaxDuration: 10

kafka:{{ include "memelo.kafka.connection" . }}
  GroupId: {{ .Values.kafka.groups.youtube }}
  RequestTopic: {{ .Values.kafka.topics.youtubeRequest }}
  ResponseTopic: {{ .Values.kafka.topics.youtubeResponse }}
{{- end }}

{{- define "memelo.config.webapp-service" -}}
log:
  Level: info

server:
  ListenAddress: :{{ (index .Values.services "webapp-service").port }}

storage-service:
  Uri: "http://storage-service:{{ (index .Values.services "storage-service").port }}"

account:
  Id: "{{ .Values.secrets.webappAccountId }}"

temp-storage:
  Endpoint: {{ .Values.s3.endpoint }}
  AccessKey: {{ .Values.secrets.s3AccessKey }}
  SecretKey: {{ .Values.secrets.s3SecretKey }}
  Bucket: {{ .Values.s3.tempBucket }}
  Secure: {{ .Values.s3.secure }}

jwt:
  Secret: "{{ .Values.secrets.webappJwtSecret }}"

frontend:
  BaseUrl: {{ .Values.webapp.baseUrl }}

postgres:
  Dsn: "postgres://{{ .Values.secrets.postgresUser }}:{{ .Values.secrets.postgresPassword }}@{{ .Values.secrets.postgresHost }}:{{ .Values.secrets.postgresPort }}/{{ .Values.postgres.webappDb }}?sslmode=disable"

kafka:{{ include "memelo.kafka.connection" . }}
  GroupId: {{ .Values.kafka.groups.webapp }}
  StorageRequestTopic: {{ .Values.kafka.topics.storageRequest }}
  StorageResponseTopic: {{ .Values.kafka.topics.storageResponse }}

job:
  MaxAttempts: 5
  LeaseSeconds: 60
  BackoffMs: 2000
  DeadlineSeconds: 1800
  UnsentSeconds: 30
  ResendSeconds: 600
  RetentionHours: 24
  TickMs: 1000
  Workers: 16
{{- end }}
