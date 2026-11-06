<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from '@/i18n'
import { useConsole } from '@/console'
import UiIcon from '@/playground/ui/UiIcon.vue'
import MediaViewDialog from './MediaViewDialog.vue'
import { failureText } from '../request'
import { downloadMedia, getMediaTask } from './api'
import MediaURL from './MediaURL.vue'

// path 是服务端视频结果的下载路径，src 是已有的视频地址，aspectRatio 是视频加载前占位框的宽高比
const props = defineProps<{
  path?: string
  src?: string
  aspectRatio?: string
  taskId?: string | undefined
}>()
const { t, logText } = useI18n()
const catalog = useConsole()
const element = ref<HTMLVideoElement>()
const downloaded = ref('')
const error = ref('')
const playing = ref(false)
const largeView = ref(false)
const expiresAt = ref<number>()
const publicURL = computed(() => (props.path?.startsWith('https://') ? props.path : undefined))
// portrait 为视频是否竖屏，加载后按视频实际宽高确定
const portrait = ref(props.aspectRatio === '9:16')
// source 是播放的视频地址
const source = computed(() => props.src ?? publicURL.value ?? downloaded.value)

function loadedMetadata(event: Event): void {
  const video = event.currentTarget as HTMLVideoElement
  portrait.value = video.videoHeight > video.videoWidth
}

watch(
  [() => props.path, () => catalog.config.value?.proxy_api_key, () => props.taskId],
  async ([path, configuredKey, taskID], _previous, onCleanup) => {
    let active = true
    onCleanup(() => (active = false))
    if (downloaded.value) URL.revokeObjectURL(downloaded.value)
    downloaded.value = ''
    error.value = ''
    expiresAt.value = undefined
    if (!path || configuredKey === undefined) return
    try {
      const id = taskID?.replace(/^operations\//, '')
      if (id?.startsWith('vid_')) {
        const task = await getMediaTask(id)
        if (!active) return
        if (task.status === 'expired') throw new Error('视频结果已过期')
        expiresAt.value = task.expires_at
      }
      if (path.startsWith('https://')) return
      const blob = await downloadMedia(path)
      if (active) downloaded.value = URL.createObjectURL(blob)
    } catch (reason) {
      if (active) error.value = failureText(reason, t('pg.videoDownloadUnreachable'))
    }
  },
  { immediate: true },
)
onUnmounted(() => {
  if (downloaded.value) URL.revokeObjectURL(downloaded.value)
})

// toggle 播放或暂停
function toggle(): void {
  const video = element.value!
  if (video.paused) void video.play()
  else video.pause()
}

// openLargeView 暂停预览并在对话框中打开大图查看
function openLargeView(): void {
  element.value!.pause()
  largeView.value = true
}

// save 下载视频文件
async function save(): Promise<void> {
  const link = document.createElement('a')
  const id = props.taskId?.replace(/^operations\//, '')
  const local = id?.startsWith('vid_')
    ? URL.createObjectURL(await downloadMedia(`/v1/videos/${encodeURIComponent(id)}/content`))
    : undefined
  link.href = local ?? source.value
  link.download = props.path ? `video-${props.path.split('/').at(-2)}.mp4` : 'video.mp4'
  link.click()
  if (local) window.setTimeout(() => URL.revokeObjectURL(local), 1000)
}
</script>

<template>
  <div class="gallery-video" :class="portrait ? 'nine-by-sixteen' : 'sixteen-by-nine'">
    <p v-if="error" class="video-error">{{ logText(error) }}</p>
    <div v-else class="video-container" :class="{ pending: !source }">
      <div v-if="!source" class="video-placeholder"></div>
      <template v-else>
        <video
          ref="element"
          class="video"
          :src="source"
          loop
          playsinline
          @loadedmetadata="loadedMetadata"
          @play="playing = true"
          @pause="playing = false"
          @click="toggle"
        ></video>
        <div class="bottom-controls-container">
          <button
            v-tooltip="playing ? t('pg.pauseVideo') : t('pg.playVideo')"
            type="button"
            ms-button
            class="ms-button-borderless ms-button-icon"
            :aria-label="playing ? t('pg.pauseVideo') : t('pg.playVideo')"
            @click="toggle"
          >
            <UiIcon :name="playing ? 'pauseCircle' : 'playCircle'" :size="20" />
          </button>
          <span class="spacer"></span>
          <button
            v-tooltip="t('pg.largeView')"
            type="button"
            ms-button
            class="ms-button-borderless ms-button-icon ms-button-small"
            :aria-label="t('pg.largeView')"
            @click="openLargeView"
          >
            <UiIcon name="fullscreen" :size="20" />
          </button>
          <button
            v-tooltip="t('pg.download')"
            type="button"
            ms-button
            class="ms-button-borderless ms-button-icon ms-button-small"
            :aria-label="t('pg.downloadVideo')"
            :disabled="catalog.config.value === null"
            @click="save"
          >
            <UiIcon name="download" :size="20" />
          </button>
        </div>
      </template>
    </div>
    <MediaURL v-if="publicURL && !error" :url="publicURL" :expires-at="expiresAt" />
    <MediaViewDialog
      v-if="source"
      v-model:open="largeView"
      :title="t('pg.generatedVideo')"
      :src="source"
      @download="save"
    />
  </div>
</template>

<style scoped>
.gallery-video {
  width: 100%;
}

.sixteen-by-nine {
  max-width: 520px;
}

.nine-by-sixteen {
  max-width: 300px;
}

.sixteen-by-nine :is(.video, .video-placeholder) {
  aspect-ratio: 16 / 9;
}

.nine-by-sixteen :is(.video, .video-placeholder) {
  aspect-ratio: 9 / 16;
}

.video-container {
  position: relative;
  display: flex;
  overflow: clip;
  border-radius: 8px;
}

.video-container.pending {
  background-color: var(--color-v3-button-container);
}

.video,
.video-placeholder {
  width: 100%;
}

.video {
  transition: scale 0.2s ease-in-out;
}

.gallery-video:hover .video {
  scale: 1.05;
}

.video-placeholder {
  animation: moving-gradient 1.7s linear infinite forwards;
  background: linear-gradient(
    290deg,
    var(--color-loading-background) 40%,
    var(--color-loading-background-contrast) 50%,
    var(--color-loading-background) 60%
  );
  background-size: 800px;
}

.bottom-controls-container {
  position: absolute;
  right: 0;
  bottom: 0;
  left: 0;
  display: flex;
  align-items: center;
  gap: 4px;
  padding: 8px;
  background: linear-gradient(180deg, transparent, rgb(0 0 0 / 20%) 30%, rgb(0 0 0 / 33%));
}

.bottom-controls-container .spacer {
  flex: 1;
}

.bottom-controls-container button {
  background: transparent;
  color: #fff;
}

.video-error {
  margin: 0;
  color: var(--color-error);
  font-size: 14px;
  line-height: 21px;
}
</style>
